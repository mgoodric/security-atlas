package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Ports that may answer on every interface, by file and service: the product's
// own front doors, the test proxy, and the observability bundle. Everything
// else is loopback unless the operator sets a _BIND.
var composeOpenPorts = map[string][]string{
	"deploy/docker/docker-compose.yml":             {"atlas:8080", "atlas:50051", "web:3000"},
	"deploy/docker/docker-compose.edge.yml":        {"atlas-edge:8080", "atlas-edge:50051", "web-edge:3000"},
	"deploy/docker/docker-compose.proxy.yml":       {"proxy:8088"},
	"deploy/watchtower/docker-compose.example.yml": {"atlas:8080"},
	"deploy/observability/docker-compose.yml": {
		"otel-collector:4317", "otel-collector:4318", "otel-collector:8889", "otel-collector:13133",
		"prometheus:9090", "tempo:3200", "tempo:9095",
	},
}

var topLevelServices = regexp.MustCompile(`(?m)^services:`)

func TestComposePublishesOnLoopbackByDefault(t *testing.T) {
	t.Parallel()
	const root = "../.."
	var files []string
	for _, dir := range []string{"deploy", "scripts"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && (strings.HasSuffix(path, ".yml") || strings.HasSuffix(path, ".yaml")) {
				files = append(files, path)
			}
			return err
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	found := map[string]bool{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var compose struct {
			Services map[string]struct {
				Ports       []string `yaml:"ports"`
				NetworkMode string   `yaml:"network_mode"`
			} `yaml:"services"`
		}
		// A compose file is one with a top-level services key, whatever its
		// name. Other YAML here (chart templates) need not parse.
		if !topLevelServices.Match(raw) {
			continue
		}
		if err := yaml.Unmarshal(raw, &compose); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		name, _ := filepath.Rel(root, file)
		found[name] = true
		// The bundle's ports are checked as rendered, in
		// compose_ports_rendered_test.go.
		_, rendered := composeBundleDataPorts[name]
		for service, def := range compose.Services {
			if def.NetworkMode == "host" {
				t.Errorf("%s: %s uses the host network", name, service)
			}
			if rendered {
				continue
			}
			for _, port := range def.Ports {
				target := port[strings.LastIndex(port, ":")+1:]
				if slices.Contains(composeOpenPorts[name], service+":"+target) {
					continue
				}
				bind, _, _ := strings.Cut(port, "}:")
				if !strings.HasSuffix(bind, "_BIND:-127.0.0.1") && !strings.HasPrefix(port, "127.0.0.1:") {
					t.Errorf("%s: %s publishes %q, not on loopback by default", name, service, port)
				}
			}
		}
	}
	for name := range composeOpenPorts {
		if !found[name] {
			t.Errorf("%s is allowlisted but was not found; update this test", name)
		}
	}
}
