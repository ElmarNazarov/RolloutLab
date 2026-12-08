// Package operator reconciles RehearsalRun custom resources into RolloutLab campaigns.
//
// It talks only to the in-cluster API server (KUBERNETES_SERVICE_HOST, service-account CA and
// token; a user-supplied API server URL is never accepted), only in its own namespace, and only
// to the rehearsalruns resource and its status. It never applies workloads to the cluster: the
// lab is created by RolloutLab workers in dedicated lab namespaces (§9, §11).
package operator

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
)

const (
	Group    = "rolloutlab.io"
	Version  = "v1alpha1"
	Resource = "rehearsalruns"
	saDir    = "/var/run/secrets/kubernetes.io/serviceaccount"
)

type RunSpec struct {
	Project    string `json:"project"`
	ReleaseID  string `json:"releaseId"`
	SpecDigest string `json:"specDigest"`
	Policy     string `json:"policy,omitempty"` // strict|advisory
	Mode       string `json:"mode,omitempty"`   // full|model
}

type RunStatus struct {
	Phase      string `json:"phase,omitempty"` // Pending|Running|Completed|Rejected|Error
	CampaignID string `json:"campaignId,omitempty"`
	State      string `json:"state,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	// GatePassed is true only for a COMPLETED campaign with verdict TESTED_PASS and a complete passing
	// gate decision, in strict and advisory RehearsalRuns alike.
	GatePassed bool `json:"gatePassed"`
	// GateExitCode is the strict CI exit code (policy.CampaignGate). Advisory RehearsalRuns always report
	// 0 here, whatever the decision; read GatePassed for the outcome.
	GateExitCode   int    `json:"gateExitCode,omitempty"`
	EvidenceDigest string `json:"evidenceDigest,omitempty"`
	BundleID       string `json:"bundleId,omitempty"`
	Message        string `json:"message,omitempty"`
	ObservedAt     string `json:"observedAt,omitempty"`
}

type Run struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		UID       string `json:"uid"`
	} `json:"metadata"`
	Spec   RunSpec   `json:"spec"`
	Status RunStatus `json:"status"`
}

// Kube is a minimal client for the rehearsalruns resource in one namespace.
type Kube struct {
	Base      string // https://host:port (in-cluster only)
	Namespace string
	Token     func() string
	HTTP      *http.Client
}

// InCluster builds the client from the pod environment only.
func InCluster() (*Kube, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not running in a cluster (KUBERNETES_SERVICE_HOST unset); the operator never accepts an API server URL")
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid service account CA")
	}
	ns, err := os.ReadFile(saDir + "/namespace")
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	return &Kube{Base: "https://" + net.JoinHostPort(host, port), Namespace: strings.TrimSpace(string(ns)),
		Token: func() string { b, _ := os.ReadFile(saDir + "/token"); return strings.TrimSpace(string(b)) },
		HTTP:  &http.Client{Transport: tr, Timeout: 30 * time.Second}}, nil
}

func (k *Kube) path(name string, status bool) string {
	p := fmt.Sprintf("%s/apis/%s/%s/namespaces/%s/%s", k.Base, Group, Version, url.PathEscape(k.Namespace), Resource)
	if name != "" {
		p += "/" + url.PathEscape(name)
	}
	if status {
		p += "/status"
	}
	return p
}

func (k *Kube) do(ctx context.Context, method, u, ctype string, body []byte, out any) error {
	req, _ := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+k.Token())
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := k.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("kube %s %d", method, resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (k *Kube) List(ctx context.Context) ([]Run, error) {
	var l struct {
		Items []Run `json:"items"`
	}
	return l.Items, k.do(ctx, "GET", k.path("", false), "", nil, &l)
}

func (k *Kube) PatchStatus(ctx context.Context, name string, st RunStatus) error {
	b, _ := json.Marshal(map[string]any{"status": st})
	return k.do(ctx, "PATCH", k.path(name, true), "application/merge-patch+json", b, nil)
}

// RolloutLab is the API client (service token with read+start scopes; it cannot approve).
type RolloutLab struct {
	Base  string
	Token string
	HTTP  *http.Client
}

type campaignDoc struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	Verdict      string `json:"verdict"`
	ResultDigest string `json:"resultDigest"`
	BundleID     string `json:"bundleId"`
	Summary      *struct {
		Gate policy.GateDecision `json:"gate"`
	} `json:"summary"`
}

// gateStatus derives the mirrored strict gate with policy.CampaignGate, the mapping shared with mcpserver
// and cli (RL-FR-35, RL-FR-22): a stored passing gate counts only when the campaign is COMPLETED with
// verdict TESTED_PASS (a gate left over from an interrupted attempt, or read during PACKAGING, never
// passes); an incomplete stored gate fails closed with 4; a blocking stored gate keeps its strict code,
// with advisory outcomes mapped to their strict code (ADVISORY_OBSERVED_UNSAFE is 3); otherwise the code
// comes from the campaign state: POLICY_DENIED 2, FAILED or INFRA_ERROR 5, anything else 4.
func gateStatus(c campaignDoc) (bool, int) {
	var g *policy.GateDecision
	if c.Summary != nil {
		g = &c.Summary.Gate
	}
	return policy.CampaignGate(domain.CampaignState(c.State), domain.Verdict(c.Verdict), g)
}

type releaseDoc struct {
	Resolved struct {
		SpecDigest string `json:"specDigest"`
	} `json:"resolved"`
}

func (r *RolloutLab) call(ctx context.Context, method, path string, hdr map[string]string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(r.Base, "/")+path, rd)
	req.Header.Set("Authorization", "Bearer "+r.Token)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		var p struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(b, &p)
		return fmt.Errorf("rolloutlab %s: %d %s %s", path, resp.StatusCode, p.Code, p.Detail)
	}
	return json.Unmarshal(b, out)
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type Operator struct {
	Kube *Kube
	RL   *RolloutLab
	Log  *slog.Logger
	Now  func() time.Time
}

func terminal(state string) bool {
	switch state {
	case "COMPLETED", "FAILED", "CANCELLED", "POLICY_DENIED", "BUDGET_EXHAUSTED":
		return true
	}
	return false
}

// Reconcile performs one pass over all runs in the namespace.
func (o *Operator) Reconcile(ctx context.Context) error {
	runs, err := o.Kube.List(ctx)
	if err != nil {
		return err
	}
	for _, run := range runs {
		st := o.reconcileOne(ctx, run)
		if st != run.Status {
			st.ObservedAt = o.Now().UTC().Format(time.RFC3339)
			if err := o.Kube.PatchStatus(ctx, run.Metadata.Name, st); err != nil {
				o.Log.Warn("status patch failed", "run", run.Metadata.Name, "err", err)
			}
		}
	}
	return nil
}

func (o *Operator) reconcileOne(ctx context.Context, run Run) RunStatus {
	st := run.Status
	st.ObservedAt = run.Status.ObservedAt
	sp := run.Spec
	if st.Phase == "Completed" || st.Phase == "Rejected" {
		return st
	}
	if !idRe.MatchString(sp.Project) || !idRe.MatchString(sp.ReleaseID) || !strings.HasPrefix(sp.SpecDigest, "sha256:") {
		st.Phase, st.Message = "Rejected", "spec.project, spec.releaseId and spec.specDigest (sha256:...) are required"
		return st
	}
	base := "/v1/projects/" + sp.Project
	if st.CampaignID == "" {
		var rel releaseDoc
		if err := o.RL.call(ctx, "GET", base+"/releases/"+sp.ReleaseID, nil, nil, &rel); err != nil {
			st.Phase, st.Message = "Error", err.Error()
			return st
		}
		if rel.Resolved.SpecDigest != sp.SpecDigest {
			st.Phase, st.Message = "Rejected", "release spec digest does not match spec.specDigest"
			return st
		}
		mode := sp.Mode
		if mode == "" {
			mode = "full"
		}
		var c campaignDoc
		if err := o.RL.call(ctx, "POST", base+"/releases/"+sp.ReleaseID+"/campaigns", map[string]string{"Idempotency-Key": "k8s:" + run.Metadata.UID},
			map[string]string{"mode": mode}, &c); err != nil {
			st.Phase, st.Message = "Error", err.Error()
			return st
		}
		st.CampaignID = c.ID
		st.Phase, st.State, st.Verdict = "Running", c.State, c.Verdict
		return st
	}
	var c campaignDoc
	if err := o.RL.call(ctx, "GET", base+"/campaigns/"+st.CampaignID, nil, nil, &c); err != nil {
		st.Message = err.Error()
		return st
	}
	st.State, st.Verdict, st.EvidenceDigest, st.BundleID, st.Message = c.State, c.Verdict, c.ResultDigest, c.BundleID, ""
	st.GatePassed, st.GateExitCode = gateStatus(c)
	if sp.Policy == "advisory" {
		// Advisory RehearsalRuns never block the pipeline: gateExitCode is always 0, also for a blocking or
		// missing gate decision. gatePassed is not relaxed: it stays false unless the campaign completed
		// with a complete passing gate, so consumers must read gatePassed, not the exit code.
		st.GateExitCode = 0
	}
	if terminal(c.State) {
		st.Phase = "Completed"
	} else if c.State == "WAITING_APPROVAL" || c.State == "WAITING_INPUT" {
		st.Phase, st.Message = "Pending", "waiting for a human reviewer or missing input in RolloutLab"
	}
	return st
}

// Run loops until ctx ends.
func (o *Operator) Run(ctx context.Context, every time.Duration) {
	for ctx.Err() == nil {
		if err := o.Reconcile(ctx); err != nil {
			o.Log.Warn("reconcile failed", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}
