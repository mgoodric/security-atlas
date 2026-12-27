package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The self-host bundle, checked as Compose renders it (#3506), so defaults and
// variables resolve as they do for an operator. Allowed all-interface ports are
// in composeOpenPorts.
var composeBundleDataPorts = map[string][]string{
	"deploy/docker/docker-compose.yml": {
		"postgres:5432", "nats:4222", "nats:8222", "minio:9000", "minio:9001",
	},
	"deploy/docker/docker-compose.edge.yml": {
		"postgres-edge:5432", "nats-edge:4222", "nats-edge:8222", "minio-edge:9000", "minio-edge:9001",
	},
}

const composeEnvExample = "../../deploy/docker/.env.example"

var composeRequiredVar = regexp.MustCompile(`\$\{([A-Za-z0-9_]+):?\?`)

func requireDockerCompose(t *testing.T) {
	t.Helper()
	out, err := exec.Command("docker", "compose", "version").CombinedOutput()
	if err == nil {
		return
	}
	// CI must not pass by skipping.
	if os.Getenv("CI") != "" {
		t.Fatalf("docker compose is required: %v\n%s", err, out)
	}
	t.Skipf("docker compose not available: %v", err)
}

// renderedPortViolations renders one compose document with envFile as the only
// source of settings and returns the ports that break the rule, plus every
// published "service:target" it saw. name is the repo path used to look up the
// allowlist and to label failures.
func renderedPortViolations(t *testing.T, name string, doc, envFile []byte) (violations, seen []string) {
	t.Helper()
	dir := t.TempDir()
	composePath := filepath.Join(dir, filepath.Base(name))
	envPath := filepath.Join(dir, "settings.env")
	for path, data := range map[string][]byte{composePath: doc, envPath: envFile} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// The environment is built from nothing, so a developer's *_BIND, *_PORT
	// and COMPOSE_* settings never reach the render. --env-file stops Compose
	// from reading a local .env.
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	if cfg := os.Getenv("DOCKER_CONFIG"); cfg != "" {
		env = append(env, "DOCKER_CONFIG="+cfg)
	}
	for _, m := range composeRequiredVar.FindAllSubmatch(doc, -1) {
		env = append(env, string(m[1])+"=placeholder")
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.Command("docker", "compose", "-f", composePath, "--env-file", envPath,
		"--profile", "*", "config", "--format", "json")
	cmd.Env, cmd.Stdout, cmd.Stderr = env, &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("render %s: %v\n%s", name, err, stderr.String())
	}
	var rendered struct {
		Services map[string]struct {
			NetworkMode string `json:"network_mode"`
			Ports       []struct {
				HostIP    string `json:"host_ip"`
				Published string `json:"published"`
				Target    int    `json:"target"`
				Protocol  string `json:"protocol"`
			} `json:"ports"`
		} `json:"services"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &rendered); err != nil {
		t.Fatalf("parse rendered %s: %v", name, err)
	}

	for service, def := range rendered.Services {
		if def.NetworkMode == "host" {
			violations = append(violations, fmt.Sprintf("%s: %s uses the host network", name, service))
		}
		for _, p := range def.Ports {
			key := fmt.Sprintf("%s:%d", service, p.Target)
			seen = append(seen, key)
			// The public list is for TCP only.
			if p.Protocol == "tcp" && slices.Contains(composeOpenPorts[name], key) {
				continue
			}
			// No host address means Docker publishes on every interface.
			if ip := net.ParseIP(p.HostIP); ip != nil && ip.IsLoopback() {
				continue
			}
			violations = append(violations, fmt.Sprintf(
				"%s: service %s publishes port %d/%s (host port %q) on host address %q, not loopback",
				name, service, p.Target, p.Protocol, p.Published, p.HostIP))
		}
	}
	return violations, seen
}

func readComposeInput(t *testing.T, path string) []byte {
	t.Helper()
	// Read in-process so the go test cache notices an edit.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRenderedBundlePublishesDataPortsOnLoopback(t *testing.T) {
	t.Parallel()
	requireDockerCompose(t)
	example := readComposeInput(t, composeEnvExample)
	for name, dataPorts := range composeBundleDataPorts {
		doc := readComposeInput(t, "../../"+name)
		for label, envFile := range map[string][]byte{"compose defaults": nil, ".env.example": example} {
			violations, seen := renderedPortViolations(t, name, doc, envFile)
			for _, v := range violations {
				t.Errorf("with %s: %s", label, v)
			}
			// Guards against a render that shows no ports and so passes.
			for _, want := range dataPorts {
				if !slices.Contains(seen, want) {
					t.Errorf("with %s: %s: expected published port %s was not rendered; update this test", label, name, want)
				}
			}
		}
	}
}

// The check above is only worth something if it fails on an opened port.
func TestRenderedBundlePortCheckCatchesOpenPorts(t *testing.T) {
	t.Parallel()
	requireDockerCompose(t)
	const base = "deploy/docker/docker-compose.yml"
	const edge = "deploy/docker/docker-compose.edge.yml"
	const pg = `"${POSTGRES_BIND:-127.0.0.1}:${POSTGRES_PORT:-5432}:5432"`

	cases := []struct {
		label, file, old, new, envAdd, want string
	}{
		{label: "bind default removed", file: base, old: pg,
			new: `"${POSTGRES_BIND}:${POSTGRES_PORT:-5432}:5432"`, want: "service postgres publishes port 5432"},
		{label: "bind default removed, edge", file: edge, old: "${EDGE_MINIO_BIND:-127.0.0.1}:${EDGE_MINIO_PORT",
			new: "${EDGE_MINIO_BIND}:${EDGE_MINIO_PORT", want: "service minio-edge publishes port 9000"},
		{label: "bind default open", file: base, old: "${NATS_BIND:-127.0.0.1}:${NATS_PORT",
			new: "${NATS_BIND:-0.0.0.0}:${NATS_PORT", want: "service nats publishes port 4222"},
		{label: "no host address", file: base, old: pg,
			new: `"${POSTGRES_PORT:-5432}:5432"`, want: "service postgres publishes port 5432"},
		{label: "container port only", file: base, old: pg,
			new: `"5432"`, want: "service postgres publishes port 5432"},
		{label: "new unlisted service", file: base, old: "\nservices:\n",
			new: "\nservices:\n  extra:\n    image: busybox\n    ports: [\"7777:7777\"]\n", want: "service extra publishes port 7777"},
		{label: "new service behind a profile", file: edge, old: "\nservices:\n",
			new: "\nservices:\n  extra:\n    image: busybox\n    profiles: [debug]\n    ports: [\"7777:7777\"]\n", want: "service extra publishes port 7777"},
		{label: "public port opened on udp", file: base, old: `:3000"`,
			new: `:3000/udp"`, want: "service web publishes port 3000/udp"},
		{label: "env example opens a bind", file: base, envAdd: "\nMINIO_CONSOLE_BIND=0.0.0.0\n",
			want: "service minio publishes port 9001"},
		{label: "IPv6 loopback passes", file: base, old: pg,
			new: `"[::1]:${POSTGRES_PORT:-5432}:5432"`},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			doc := string(readComposeInput(t, "../../"+tc.file))
			if tc.old != "" {
				if !strings.Contains(doc, tc.old) {
					t.Fatalf("%s no longer contains %q; update this case", tc.file, tc.old)
				}
				doc = strings.Replace(doc, tc.old, tc.new, 1)
			}
			envFile := append(readComposeInput(t, composeEnvExample), tc.envAdd...)
			if tc.envAdd == "" {
				envFile = nil
			}
			violations, _ := renderedPortViolations(t, tc.file, []byte(doc), envFile)
			if tc.want == "" {
				if len(violations) != 0 {
					t.Fatalf("want no violations, got %q", violations)
				}
				return
			}
			if len(violations) != 1 || !strings.HasPrefix(violations[0], tc.file+": "+tc.want) {
				t.Fatalf("want one violation starting %q, got %q", tc.file+": "+tc.want, violations)
			}
		})
	}
}

// Not parallel: it sets process environment.
func TestRenderedBundlePortCheckIgnoresCallerEnvironment(t *testing.T) {
	requireDockerCompose(t)
	const base = "deploy/docker/docker-compose.yml"
	doc := readComposeInput(t, "../../"+base)

	t.Setenv("POSTGRES_BIND", "0.0.0.0")
	t.Setenv("POSTGRES_PORT", "0.0.0.0:5432")
	if violations, _ := renderedPortViolations(t, base, doc, nil); len(violations) != 0 {
		t.Errorf("caller settings caused a failure: %q", violations)
	}

	t.Setenv("POSTGRES_BIND", "127.0.0.1")
	open := bytes.Replace(doc, []byte("${POSTGRES_BIND:-127.0.0.1}"), []byte("${POSTGRES_BIND}"), 1)
	if violations, _ := renderedPortViolations(t, base, open, nil); len(violations) != 1 {
		t.Errorf("caller settings hid a failure: %q", violations)
	}
}
