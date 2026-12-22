// Command rolloutbench-lab runs the lab-level RolloutBench (RL-NFR-05, RL-NFR-06, RL-T-08, RL-T-23):
// the generated campaign catalogue (internal/benchlab) through the campaign engine on the Docker lab
// runtime, resumably, with per-case results, replays, the static linter arm and the metrics.
//
// Normally run by scripts/bench/lab.sh (just bench-lab) inside the pinned Go container with the
// Docker socket. Modes:
//
//	rolloutbench-lab -verify-manifest            check benchmarks/lab/manifest.json against the catalogue
//	rolloutbench-lab -write-manifest             regenerate it (a new benchmark version; review the diff)
//	rolloutbench-lab -export-sql DIR             write each PostgreSQL case's SQL change for squawk
//	rolloutbench-lab [-mode eval]                run every case (development and holdout), then summarise
//	rolloutbench-lab -mode dev [-case ID,...]    development cases only; a holdout id is refused
//	rolloutbench-lab -summary-only               recompute the summary from the per-case results
//	rolloutbench-lab -lab model                  model-only dry run (no lab evidence; separate -out)
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/benchlab"
)

func main() {
	var (
		repo       = flag.String("repo", ".", "repository root")
		out        = flag.String("out", "", "results directory (default benchmarks/results/lab, or benchmarks/results/lab-model-dryrun with -lab model)")
		state      = flag.String("state", "", "engine state (CAS, signing key, bundles; default <out>/.state)")
		mode       = flag.String("mode", "eval", "eval (all cases) or dev (development cases only)")
		caseIDs    = flag.String("case", "", "comma-separated case ids (dev mode)")
		labMode    = flag.String("lab", "docker", "docker (lab campaigns) or model (model-only dry run)")
		replays    = flag.Int("replays", 1, "reruns of each completed campaign from its signed bundle")
		squawkDir  = flag.String("squawk-dir", "", "raw squawk outputs (default <out>/squawk)")
		writeMan   = flag.Bool("write-manifest", false, "regenerate "+benchlab.ManifestPath+" and exit")
		verifyMan  = flag.Bool("verify-manifest", false, "verify "+benchlab.ManifestPath+" and exit")
		exportSQL  = flag.String("export-sql", "", "write each PostgreSQL case's SQL change into this directory and exit")
		summary    = flag.Bool("summary-only", false, "only recompute the summary from per-case results")
		listCases  = flag.Bool("list", false, "list development case ids and exit")
		timeoutMin = flag.Int("campaign-timeout", 45, "minutes per campaign")
	)
	flag.Parse()
	if *labMode != "docker" && *labMode != "model" {
		log.Fatalf("-lab %q: docker or model", *labMode)
	}
	if *out == "" {
		*out = filepath.Join(*repo, "benchmarks", "results", "lab")
		if *labMode == "model" {
			*out = filepath.Join(*repo, "benchmarks", "results", "lab-model-dryrun")
		}
	}
	if *state == "" {
		*state = filepath.Join(*out, ".state")
	}
	if *squawkDir == "" {
		*squawkDir = filepath.Join(*out, "squawk")
	}
	scratch, err := os.MkdirTemp("", "rolloutbench-lab-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(scratch)

	cat, err := benchlab.LoadCatalogue(*repo, filepath.Join(scratch, "catalogue"))
	if err != nil {
		log.Fatal(err)
	}
	manPath := filepath.Join(*repo, filepath.FromSlash(benchlab.ManifestPath))
	if *writeMan {
		b, err := benchlab.MarshalManifest(benchlab.BuildManifest(cat))
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(manPath, b, 0o644); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("wrote %s: %d cases, holdout %d\n", benchlab.ManifestPath, len(cat.Cases), len(cat.HoldoutIDs))
		return
	}
	committed, err := os.ReadFile(manPath)
	if err != nil {
		log.Fatal(err)
	}
	// Expected outcomes are those recorded before the run: refuse to run against a drifted manifest.
	if err := benchlab.VerifyManifest(cat, committed); err != nil {
		log.Fatal(err)
	}
	if *verifyMan {
		fmt.Printf("%s matches the catalogue (%d cases, holdout %d committed)\n", benchlab.ManifestPath, len(cat.Cases), len(cat.HoldoutIDs))
		return
	}
	if *listCases {
		dev, _ := benchlab.Tuning(cat.Cases, cat.Holdout, nil)
		for _, c := range dev {
			fmt.Println(c.ID)
		}
		return
	}
	if *exportSQL != "" {
		n, err := benchlab.ExportSQL(*repo, filepath.Join(scratch, "sql"), *exportSQL, cat.Cases)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("exported %d SQL changes to %s\n", n, *exportSQL)
		return
	}

	var cases []benchlab.Case
	var ids []string
	if *caseIDs != "" {
		ids = strings.Split(*caseIDs, ",")
	}
	switch *mode {
	case "dev":
		if cases, err = benchlab.Tuning(cat.Cases, cat.Holdout, ids); err != nil {
			log.Fatal(err)
		}
	case "eval":
		if len(ids) > 0 {
			log.Fatal("-case is a development path: use -mode dev (eval runs the whole catalogue)")
		}
		// Development cases first, then the holdout.
		dev, _ := benchlab.Tuning(cat.Cases, cat.Holdout, nil)
		cases = dev
		for _, c := range cat.Cases {
			if cat.Holdout[c.ID] {
				cases = append(cases, c)
			}
		}
	default:
		log.Fatalf("-mode %q: eval or dev", *mode)
	}

	casesDir := filepath.Join(*out, "cases")
	if !*summary {
		l, err := benchlab.NewEngineLab(*state, *labMode == "docker")
		if err != nil {
			log.Fatal(err)
		}
		l.Timeout = time.Duration(*timeoutMin) * time.Minute
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		r := &benchlab.Runner{RepoRoot: *repo, OutDir: *out, WorkDir: filepath.Join(scratch, "work"), Lab: l, LabMode: *labMode,
			Replays: *replays, SquawkDir: *squawkDir, Log: func(f string, a ...any) { log.Printf(f, a...) }}
		if err := r.Run(ctx, cat, cases); err != nil {
			log.Printf("run stopped: %v (per-case results so far are kept; rerun to resume)", err)
		}
	}
	host := benchlab.DetectHost()
	host.DockerVersion = os.Getenv("ROLLOUTLAB_BENCH_DOCKER_VERSION")
	host.DockerOS = os.Getenv("ROLLOUTLAB_BENCH_DOCKER_OS")
	host.DockerCPUs, _ = strconv.Atoi(os.Getenv("ROLLOUTLAB_BENCH_DOCKER_CPUS"))
	host.DockerMemory, _ = strconv.ParseInt(os.Getenv("ROLLOUTLAB_BENCH_DOCKER_MEMORY"), 10, 64)
	setup, _ := strconv.ParseFloat(os.Getenv("ROLLOUTLAB_BENCH_SETUP_SECONDS"), 64)
	name := "rolloutbench-lab-v1.json"
	if *labMode == "model" {
		name = "rolloutbench-lab-v1-model-dryrun.json"
	}
	s, err := benchlab.WriteSummary(filepath.Join(*out, name), cat, casesDir, host,
		benchlab.SummaryOptions{Replays: *replays, LabMode: *labMode, SetupSeconds: setup, GitCommit: os.Getenv("ROLLOUTLAB_BENCH_GIT_COMMIT")})
	if err != nil {
		log.Fatal(err)
	}
	m := s.Metrics
	fmt.Printf("RolloutBench lab v1 (%s): %d/%d campaigns completed\n", *labMode, m.Run, m.Cases)
	fmt.Printf("  false TESTED_PASS: %d (target 0) %v\n", m.FalseTestedPass, m.FalseTestedPassCases)
	fmt.Printf("  holdout alternatives found and lab-confirmed: %d/%d = %.2f (target >= %.2f)\n", m.HoldoutAlternatives.Found, m.HoldoutAlternatives.Total, m.HoldoutAlternatives.Share, m.HoldoutAlternatives.Target)
	fmt.Printf("  replay identical: %d/%d = %.2f (target >= %.2f)\n", m.Replay.Identical, m.Replay.Attempted, m.Replay.Rate, m.Replay.Target)
	fmt.Printf("  backend coverage complete (positive and negative everywhere): %v\n", m.CoverageComplete)
	fmt.Printf("  summary: %s\n", filepath.Join(*out, name))
}
