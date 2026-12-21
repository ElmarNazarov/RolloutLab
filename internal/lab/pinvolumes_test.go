package lab

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// tarOf renders a tar stream with the given entry names (directories end in "/").
func tarOf(t *testing.T, names ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, n := range names {
		h := &tar.Header{Name: n, Mode: 0o644, Typeflag: tar.TypeReg}
		if strings.HasSuffix(n, "/") {
			h.Typeflag, h.Mode = tar.TypeDir, 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// RL-FR-35, RL-FR-11: pinning an image records its content ID, every VOLUME path of its
// configuration (sorted) and whether the image ships content under each, so the Kubernetes lab,
// which cannot read image configuration, gets them from the pin; the probe container is removed.
func TestPinImageRecordsVolumes(t *testing.T) {
	id := "sha256:" + strings.Repeat("c", 64)
	removed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path[strings.Index(r.URL.Path[1:], "/")+1:]
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/images/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": id, "Config": map[string]any{"Volumes": map[string]any{"/srv/data": struct{}{}, "/cache": struct{}{}}}})
		case r.Method == http.MethodPost && p == "/containers/create":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "probe1"})
		case r.Method == http.MethodGet && p == "/containers/probe1/archive":
			if r.URL.Query().Get("path") == "/srv/data" {
				_, _ = w.Write(tarOf(t, "data/", "data/seed.json"))
				return
			}
			_, _ = w.Write(tarOf(t, "cache/"))
		case r.Method == http.MethodDelete && p == "/containers/probe1":
			removed = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c, err := NewDockerClient("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	gotID, vols, err := (&DockerRuntime{C: c}).PinImage(context.Background(), "example/app:v1")
	if err != nil {
		t.Fatal(err)
	}
	want := []releases.PinnedVolume{{Path: "/cache"}, {Path: "/srv/data", ShipsContent: true}}
	if gotID != id || len(vols) != 2 || vols[0] != want[0] || vols[1] != want[1] || !removed {
		t.Fatalf("pin %s %+v removed=%v", gotID, vols, removed)
	}
}
