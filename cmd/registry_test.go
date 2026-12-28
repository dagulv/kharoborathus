package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
)

type fakeImporter struct {
	got [][]byte
	err error
}

func (f *fakeImporter) ImportRegistry(_ context.Context, data []byte) error {
	f.got = append(f.got, data)
	return f.err
}

func TestImportRegistry(t *testing.T) {
	const marker = "secret-registry-content"
	content := []byte(`{"issuers":"` + marker + `"}` + "\n")

	write := func(t *testing.T, data []byte) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "registry.json")
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}

	for _, c := range []struct {
		name   string
		file   func(t *testing.T) string
		reject error
		want   [][]byte // bytes of each importer call
		errors int
	}{
		{name: "unset", file: func(*testing.T) string { return "" }},
		{name: "missing file", file: func(t *testing.T) string { return filepath.Join(t.TempDir(), "registry.json") }, errors: 1},
		{name: "unreadable path", file: func(t *testing.T) string { return t.TempDir() }, errors: 1},
		{name: "rejected", file: func(t *testing.T) string { return write(t, content) }, reject: postgres.ErrVerification, want: [][]byte{content}, errors: 1},
		{name: "empty file", file: func(t *testing.T) string { return write(t, nil) }, reject: postgres.ErrVerification, want: [][]byte{{}}, errors: 1},
		{name: "valid", file: func(t *testing.T) string { return write(t, content) }, want: [][]byte{content}},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := c.file(t)
			s := &fakeImporter{err: c.reject}
			var out bytes.Buffer

			importRegistry(t.Context(), s, file, slog.New(slog.NewJSONHandler(&out, nil)))

			if len(s.got) != len(c.want) {
				t.Fatalf("importer calls: got %d, want %d", len(s.got), len(c.want))
			}
			for i := range c.want {
				if !bytes.Equal(s.got[i], c.want[i]) {
					t.Fatalf("importer bytes: got %q, want %q", s.got[i], c.want[i])
				}
			}

			logged := out.String()
			// JSONHandler writes a []byte attribute as base64.
			if strings.Contains(logged, marker) || strings.Contains(logged, base64.StdEncoding.EncodeToString(content)) {
				t.Fatalf("file contents logged: %s", logged)
			}
			if file == "" && logged != "" {
				t.Fatalf("logged without a file: %s", logged)
			}

			failures := 0
			for line := range strings.Lines(logged) {
				var r struct{ Level, Msg string }
				if err := json.Unmarshal([]byte(line), &r); err != nil {
					t.Fatal(err)
				}
				if r.Level != slog.LevelError.String() {
					continue
				}
				failures++
				if r.Msg != "research registry not imported" {
					t.Fatalf("message: %q", r.Msg)
				}
			}
			if failures != c.errors {
				t.Fatalf("errors logged: got %d, want %d: %s", failures, c.errors, logged)
			}
		})
	}
}
