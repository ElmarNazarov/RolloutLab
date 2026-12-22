package boot

import (
	"context"
	"strings"
	"testing"
)

// RL-NFR-20: the team-profile S3 CAS is configured only by the server environment and never falls
// back to the local file CAS when its configuration is partial or the endpoint is unreachable.
func TestCASS3ConfigFailsLoudly(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_TRUSTED_KEYS", "")
	for name, env := range map[string]map[string]string{
		"partial":     {"ROLLOUTLAB_CAS_S3_ENDPOINT": "http://127.0.0.1:1", "ROLLOUTLAB_CAS_S3_BUCKET": ""},
		"unreachable": {"ROLLOUTLAB_CAS_S3_ENDPOINT": "http://127.0.0.1:1", "ROLLOUTLAB_CAS_S3_BUCKET": "cas", "ROLLOUTLAB_CAS_S3_ACCESS_KEY": "a", "ROLLOUTLAB_CAS_S3_SECRET_KEY": "s"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, k := range []string{"ENDPOINT", "BUCKET", "ACCESS_KEY", "SECRET_KEY", "ACCESS_KEY_FILE", "SECRET_KEY_FILE"} {
				t.Setenv("ROLLOUTLAB_CAS_S3_"+k, env["ROLLOUTLAB_CAS_S3_"+k])
			}
			p, err := Open(context.Background(), Config{DataDir: t.TempDir(), NoLab: true})
			if err == nil {
				p.Close()
				t.Fatal("Open must fail")
			}
		})
	}
}

func TestCASBackendDescription(t *testing.T) {
	t.Setenv("ROLLOUTLAB_CAS_S3_ENDPOINT", "http://minio:9000")
	t.Setenv("ROLLOUTLAB_CAS_S3_BUCKET", "rolloutlab-cas")
	t.Setenv("ROLLOUTLAB_CAS_S3_KEY_PREFIX", "cas")
	t.Setenv("ROLLOUTLAB_CAS_S3_ACCESS_KEY", "ak")
	t.Setenv("ROLLOUTLAB_CAS_S3_SECRET_KEY", "very-secret")
	c := Config{DataDir: t.TempDir()}
	c.FromEnv()
	if c.Err() != nil {
		t.Fatal(c.Err())
	}
	got := c.CASBackend()
	if got != "s3 http://minio:9000/rolloutlab-cas/cas/" || strings.Contains(got, "very-secret") {
		t.Fatalf("backend %q", got)
	}
	if (Config{DataDir: "/d"}).CASBackend() == "" {
		t.Fatal("file backend empty")
	}
}
