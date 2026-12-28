package main

import (
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const infraDir = "../../infra/research"

// readSettings accepts only lines that systemd and a plain KEY=VALUE reader understand the same way.
func readSettings(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(infraDir, "worker.env"))
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || !regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`).MatchString(name) || strings.ContainsAny(value, "\"'\\ \t\r") {
			t.Fatalf("line %q is not plain NAME=value", line)
		}
		if _, ok := settings[name]; ok {
			t.Fatalf("%s is set twice", name)
		}
		settings[name] = value
	}
	return settings
}

func TestWorkerSettings(t *testing.T) {
	settings := readSettings(t)
	for name, want := range map[string]string{
		"RESEARCH_ENV":           "production",
		"RESEARCH_LISTEN":        "127.0.0.1:8790",
		"RESEARCH_STORAGE":       "s3",
		"RESEARCH_S3_REGION":     "europe-3",
		"RESEARCH_S3_BUCKET":     "kharoborathus-research",
		"RESEARCH_S3_PREFIX":     "production",
		"RESEARCH_PROFILES":      "/etc/kharo/profiles.json",
		"RESEARCH_DRAFT":         "false",
		"RESEARCH_DAILY_LIMIT":   "1",
		"RESEARCH_POLL_DEADLINE": "6h",
		"RESEARCH_DSH":           "/opt/kharo/current/harness/node_modules/.bin/dsh",
		"KHARO_API":              "https://api.kharoborathus.dagulv.me",
		"KHARO_DUCKDB":           "/srv/market/market.duckdb",
		"KHARO_MCP":              "/opt/kharo/current/kharo-mcp",
		"KHARO_DISCOVERY":        "false",
		"KHARO_LOCAL_CASES":      "false",
	} {
		if got, ok := settings[name]; !ok || got != want {
			t.Errorf("%s = %q, set %t; want %q", name, got, ok, want)
		}
	}
	if _, ok := settings["RESEARCH_S3_ENDPOINT"]; !ok {
		t.Error("RESEARCH_S3_ENDPOINT has no line for the deploy script to fill in")
	}
	host, _, err := net.SplitHostPort(settings["RESEARCH_LISTEN"])
	if err != nil || !net.ParseIP(host).IsLoopback() {
		t.Errorf("RESEARCH_LISTEN %q is not a loopback address", settings["RESEARCH_LISTEN"])
	}
	for name, value := range settings {
		if strings.HasPrefix(value, "/opt/") && !strings.HasPrefix(value, "/opt/kharo/current/") {
			t.Errorf("%s = %q is outside /opt/kharo/current", name, value)
		}
	}
}

func TestWorkerSettingsHoldNoSecrets(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(infraDir, "worker.env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"MARKET_DATABASE_URL", "KHARO_ADMIN_SESSION", "RESEARCH_TOKEN", "RESEARCH_PREVIOUS_TOKEN", "RESEARCH_S3_ACCESS_KEY", "RESEARCH_S3_SECRET_KEY", "DEEPSEEK_API_KEY"} {
		if strings.Contains(string(data), name) {
			t.Errorf("worker.env mentions %s", name)
		}
	}
	for name := range readSettings(t) {
		if regexp.MustCompile(`TOKEN|SECRET|PASSWORD|KEY|SESSION|DATABASE`).MatchString(name) {
			t.Errorf("worker.env sets %s, which looks like a secret", name)
		}
	}
}

func TestWorkerSettingsAreRead(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range regexp.MustCompile(`\benv\("([A-Z0-9_]+)"\)`).FindAllStringSubmatch(string(source), -1) {
			read[match[1]] = true
		}
	}
	if !read["RESEARCH_ENV"] {
		t.Fatal("found no settings in the program source")
	}
	for name := range readSettings(t) {
		if !read[name] {
			t.Errorf("researchd never reads %s", name)
		}
	}
}

func TestServiceFile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(infraDir, "researchd.service"))
	if err != nil {
		t.Fatal(err)
	}
	sections := map[string][]string{}
	var section string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			sections[section] = append(sections[section], line)
		}
	}
	// systemd ignores a line in the wrong section, StartLimitIntervalSec above all.
	for section, lines := range map[string][]string{
		"[Unit]": {
			"After=network-online.target postgresql.service",
			"Wants=network-online.target",
			"Requires=postgresql.service",
			"StartLimitIntervalSec=0",
		},
		"[Service]": {
			"User=research",
			"Group=research",
			"Environment=PATH=/usr/local/bin:/usr/bin:/bin",
			"EnvironmentFile=/etc/kharo/worker.env",
			"EnvironmentFile=/etc/kharo/worker.secrets",
			"ExecStart=/opt/kharo/current/researchd",
			"Restart=on-failure",
			"RestartSec=10",
			"TimeoutStopSec=45",
			"KillMode=control-group",
			"PrivateTmp=yes",
			"ProtectHome=yes",
			"ProtectSystem=strict",
			"NoNewPrivileges=yes",
			"UMask=0077",
		},
		// Without it the service stays down after a reboot.
		"[Install]": {"WantedBy=multi-user.target"},
	} {
		for _, line := range lines {
			if !slices.Contains(sections[section], line) {
				t.Errorf("%s has no line %q", section, line)
			}
		}
	}
	files := slices.DeleteFunc(slices.Clone(sections["[Service]"]), func(line string) bool { return !strings.HasPrefix(line, "EnvironmentFile=") })
	if len(files) != 2 {
		t.Errorf("got %q, want only the two files in /etc/kharo", files)
	}
}
