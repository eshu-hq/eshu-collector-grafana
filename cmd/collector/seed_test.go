// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdkseed "github.com/eshu-hq/eshu-sdk/collector/seed"

	collector "github.com/eshu-hq/eshu-collector-grafana"
)

func TestRunSeedWritesCollectorAndManifest(t *testing.T) {
	dest := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(),
		[]string{"seed", "--dest", dest},
		nil, &stdout, &stderr, func(string) string { return "" }); err != nil {
		t.Fatalf("seed failed: %v", err)
	}
	bin := filepath.Join(dest, "collector")
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatalf("seed did not write collector: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("seeded collector is not executable: %v", info.Mode())
	}
	got, err := os.ReadFile(filepath.Join(dest, "manifest.yaml"))
	if err != nil {
		t.Fatalf("seed did not write manifest.yaml: %v", err)
	}
	if string(got) != string(collector.ManifestYAML) {
		t.Fatal("seeded manifest.yaml differs from the embedded manifest")
	}
}

func TestRunSeedRequiresDest(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"seed"},
		nil, &stdout, &stderr, os.Getenv); err == nil {
		t.Fatal("seed without --dest must fail")
	}
}

func TestRunSeedRejectsBadFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"seed", "--bogus"},
		nil, &stdout, &stderr, os.Getenv); err == nil {
		t.Fatal("seed with an unknown flag must fail")
	}
}

func TestRunSeedFailsWhenDestIsReadOnly(t *testing.T) {
	dest := t.TempDir()
	if err := os.Chmod(dest, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dest, 0o755) })
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(),
		[]string{"seed", "--dest", dest},
		nil, &stdout, &stderr, os.Getenv); err == nil {
		t.Fatal("seed into a read-only dest must fail")
	}
}

func TestRunSeedFailsWhenManifestPathIsADirectory(t *testing.T) {
	dest := t.TempDir()
	// The collector binary writes first; a directory at the manifest path
	// fails only the manifest write.
	if err := os.Mkdir(filepath.Join(dest, "manifest.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(),
		[]string{"seed", "--dest", dest},
		nil, &stdout, &stderr, os.Getenv); err == nil {
		t.Fatal("seed with a directory at the manifest path must fail")
	}
}

func TestRunSeedStampsImageRefIntoManifest(t *testing.T) {
	dest := t.TempDir()
	ref := "ghcr.io/example/coll@sha256:" + strings.Repeat("a", 64)
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(),
		[]string{"seed", "--dest", dest, "--image-ref", ref},
		nil, &stdout, &stderr, os.Getenv); err != nil {
		t.Fatalf("seed failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "manifest.yaml"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if !strings.Contains(string(got), "image: "+ref) {
		t.Fatal("seeded manifest does not carry the stamped image reference")
	}
	if !strings.Contains(stdout.String(), "seeded collector sha256:") {
		t.Fatalf("seed report = %q, want the binary line", stdout.String())
	}
}

func TestRunSeedStampsImageRefFromEnvironment(t *testing.T) {
	dest := t.TempDir()
	ref := "ghcr.io/example/coll@sha256:" + strings.Repeat("b", 64)
	getenv := func(key string) string {
		if key == "COLLECTOR_IMAGE_REF" {
			return ref + "\n"
		}
		return ""
	}
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"seed", "--dest", dest},
		nil, &stdout, &stderr, getenv); err != nil {
		t.Fatalf("seed failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "manifest.yaml"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if !strings.Contains(string(got), "image: "+ref) {
		t.Fatal("seeded manifest does not carry the environment image reference")
	}
}

func TestRunSeedErrorsKeepSDKCauses(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want error
	}{
		{"missing dest", []string{"seed"}, sdkseed.ErrUsage},
		{"unknown flag", []string{"seed", "--bogus"}, sdkseed.ErrUsage},
		{"bad image ref", []string{"seed", "--dest", "x", "--image-ref", "latest"}, sdkseed.ErrInvalidImageRef},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := run(context.Background(), tc.args, nil, &stdout, &stderr, func(string) string { return "" })
			if !errors.Is(err, tc.want) {
				t.Fatalf("run() error = %v, want errors.Is %v", err, tc.want)
			}
		})
	}
}

func TestRunSeedFailsWhenDestIsAFile(t *testing.T) {
	f, err := os.CreateTemp("", "seed-dest")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(f.Name()); err != nil {
			t.Errorf("remove temp file: %v", err)
		}
	}()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(),
		[]string{"seed", "--dest", f.Name()},
		nil, &stdout, &stderr, os.Getenv); err == nil {
		t.Fatal("seed into a file path must fail")
	}
}

type failingWriter struct{}

var errTestWrite = errors.New("test writer fails")

func (failingWriter) Write([]byte) (int, error) { return 0, errTestWrite }

func TestRunSeedFailsWhenStdoutWriteFails(t *testing.T) {
	dest := t.TempDir()
	var stderr bytes.Buffer
	err := run(context.Background(),
		[]string{"seed", "--dest", dest},
		nil, failingWriter{}, &stderr, func(string) string { return "" })
	if err == nil {
		t.Fatal("seed with a failing report writer must fail")
	}
	if !errors.Is(err, errTestWrite) {
		t.Fatalf("run() error = %v, want errors.Is %v", err, errTestWrite)
	}
}
