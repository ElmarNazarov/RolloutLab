// Command operator reconciles RehearsalRun resources into RolloutLab campaigns (in-cluster only).
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/operator"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	kube, err := operator.InCluster()
	if err != nil {
		log.Error("startup", "err", err)
		os.Exit(5)
	}
	server := os.Getenv("ROLLOUTLAB_SERVER")
	tok, err := os.ReadFile(os.Getenv("ROLLOUTLAB_TOKEN_FILE"))
	if server == "" || err != nil {
		log.Error("ROLLOUTLAB_SERVER and ROLLOUTLAB_TOKEN_FILE (mounted secret) are required")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	o := &operator.Operator{Kube: kube, RL: &operator.RolloutLab{Base: server, Token: strings.TrimSpace(string(tok)), HTTP: &http.Client{Timeout: 30 * time.Second}},
		Log: log, Now: time.Now}
	log.Info("operator started", "namespace", kube.Namespace)
	o.Run(ctx, 10*time.Second)
}
