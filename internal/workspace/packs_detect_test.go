package workspace

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func seedFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDetectDomainPacksAllFive(t *testing.T) {
	cases := []struct {
		name      string
		files     map[string]string
		dirs      []string
		wantPacks []string
		wantKind  string
	}{
		{
			name: "cli go repo has no packs",
			files: map[string]string{
				"go.mod":                   "module example.com/mycli\n\ngo 1.24\n",
				"Dockerfile":               "FROM scratch\n",
				".github/workflows/ci.yml": "name: ci\n",
			},
			wantPacks: nil,
			wantKind:  "service",
		},
		{
			name: "backend go service",
			files: map[string]string{
				"go.mod": "module example.com/api\n\nrequire github.com/jackc/pgx/v5 v5.6.0\n",
			},
			wantPacks: []string{"backend"},
			wantKind:  "backend",
		},
		{
			name: "frontend react app",
			files: map[string]string{
				"package.json": `{"dependencies":{"react":"^19.0.0","vite":"^6.0.0"}}`,
			},
			wantPacks: []string{"frontend"},
			wantKind:  "frontend",
		},
		{
			name: "fullstack backend and frontend",
			files: map[string]string{
				"package.json": `{"dependencies":{"react":"^19.0.0","express":"^4.21.0"}}`,
			},
			wantPacks: []string{"backend", "frontend"},
			wantKind:  "frontend",
		},
		{
			name: "ios xcode project",
			dirs: []string{"MyApp.xcodeproj"},
			wantPacks: []string{"ios"},
			wantKind:  "ios",
		},
		{
			name: "android gradle project not misclassified as backend",
			files: map[string]string{
				"app/build.gradle.kts": `plugins { id("com.android.application") }`,
			},
			wantPacks: []string{"android"},
			wantKind:  "android",
		},
		{
			name: "backend graphql prisma and nestjs scope",
			files: map[string]string{
				"schema.graphql": "type Query { ok: Boolean }\n",
			},
			wantPacks: []string{"backend"},
			wantKind:  "backend",
		},
		{
			name: "backend nestjs scoped package",
			files: map[string]string{
				"package.json": `{"dependencies":{"@nestjs/graphql":"^12.0.0"}}`,
			},
			wantPacks: []string{"backend"},
			wantKind:  "backend",
		},
		{
			name:      "backend multi-file prisma dir",
			dirs:      []string{"prisma"},
			wantPacks: []string{"backend"},
			wantKind:  "backend",
		},
		{
			name: "devops infra repo",
			files: map[string]string{
				"main.tf": `resource "null_resource" "x" {}`,
			},
			wantPacks: []string{"devops"},
			wantKind:  "devops",
		},
		{
			name: "devops caddy reverse proxy and docker compose stack",
			files: map[string]string{
				"docker-compose.yml":           "services:\n  caddy:\n    image: caddy:2\n",
				"Caddyfile":                    "import sites/*.caddy\n",
				"sites/app.caddy":              "example.com {\n  reverse_proxy app:8080\n}\n",
				"deploy.sh":                    "#!/usr/bin/env bash\ndocker compose up -d\n",
				".github/workflows/deploy.yml": "name: deploy\n",
			},
			wantPacks: []string{"devops"},
			wantKind:  "devops",
		},
		{
			name: "devops pure compose stack without app manifest",
			files: map[string]string{
				"docker-compose.yml": "services:\n  gatus:\n    image: twinproduction/gatus:v5\n",
				"deploy.sh":          "#!/usr/bin/env bash\n",
			},
			wantPacks: []string{"devops"},
			wantKind:  "devops",
		},
		{
			name: "devops kustomize and ansible config",
			files: map[string]string{
				"kustomization.yaml": "resources:\n  - deployment.yaml\n",
			},
			wantPacks: []string{"devops"},
			wantKind:  "devops",
		},
		{
			name: "cli go repo with compose fixture stays pack-free",
			files: map[string]string{
				"go.mod":             "module example.com/mycli\n\ngo 1.24\n",
				"docker-compose.yml": "services:\n  fixture:\n    image: alpine:3.20\n",
			},
			wantPacks: nil,
			wantKind:  "service",
		},
		{
			name: "frontend spa with caddyfile and compose stays frontend only",
			files: map[string]string{
				"package.json":       `{"dependencies":{"react":"^19.0.0","vite":"^6.0.0"}}`,
				"Caddyfile":          ":80 {\n  file_server\n}\n",
				"docker-compose.yml": "services:\n  web:\n    build: .\n",
			},
			wantPacks: []string{"frontend"},
			wantKind:  "frontend",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			seedFiles(t, dir, tc.files)
			for _, d := range tc.dirs {
				if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			info, err := DetectRepoKind(dir, "")
			if err != nil {
				t.Fatalf("DetectRepoKind: %v", err)
			}
			if !reflect.DeepEqual(info.Packs, tc.wantPacks) {
				t.Fatalf("Packs = %v, want %v", info.Packs, tc.wantPacks)
			}
			if info.Kind != tc.wantKind {
				t.Fatalf("Kind = %q, want %q", info.Kind, tc.wantKind)
			}
		})
	}
}

func TestDetectRepoKindExplicitOverride(t *testing.T) {
	dir := t.TempDir()
	seedFiles(t, dir, map[string]string{
		"go.mod": "module example.com/cli\n",
	})
	info, err := DetectRepoKind(dir, "devops")
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != "devops" || !reflect.DeepEqual(info.Packs, []string{"devops"}) {
		t.Fatalf("unexpected override result: %+v", info)
	}

	// Explicit kind="service" on a React repo must not leak "frontend" pack.
	feDir := t.TempDir()
	seedFiles(t, feDir, map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
	})
	svcInfo, err := DetectRepoKind(feDir, "service")
	if err != nil {
		t.Fatal(err)
	}
	if svcInfo.IsFrontend || len(svcInfo.Packs) != 0 {
		t.Fatalf("explicit kind=service must not leak frontend pack: %+v", svcInfo)
	}
}

func BenchmarkDetectRepoKind(b *testing.B) {
	cases := []struct {
		name  string
		files map[string]string
		dirs  []string
	}{
		{
			name: "cli_zero_pack",
			files: map[string]string{
				"go.mod":                   "module example.com/cli\n\ngo 1.24\n",
				"Dockerfile":               "FROM scratch\n",
				".github/workflows/ci.yml": "name: ci\n",
			},
		},
		{
			name: "backend",
			files: map[string]string{
				"go.mod": "module example.com/api\n\nrequire github.com/jackc/pgx/v5 v5.6.0\n",
			},
		},
		{
			name: "frontend",
			files: map[string]string{
				"package.json": `{"dependencies":{"react":"^19.0.0","vite":"^6.0.0"}}`,
				"DESIGN.md":    "# Design\n",
			},
		},
		{
			name: "fullstack",
			files: map[string]string{
				"package.json": `{"dependencies":{"react":"^19.0.0","@nestjs/core":"^10.0.0"}}`,
			},
			dirs: []string{"prisma"},
		},
		{
			name: "devops",
			files: map[string]string{
				"main.tf": `resource "null_resource" "x" {}`,
			},
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			dir := b.TempDir()
			for rel, body := range tc.files {
				full := filepath.Join(dir, filepath.FromSlash(rel))
				_ = os.MkdirAll(filepath.Dir(full), 0o755)
				_ = os.WriteFile(full, []byte(body), 0o644)
			}
			for _, d := range tc.dirs {
				_ = os.MkdirAll(filepath.Join(dir, d), 0o755)
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := DetectRepoKind(dir, ""); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
