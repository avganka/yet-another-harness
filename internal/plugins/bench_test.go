package plugins

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"yah/internal/core"
	"yah/internal/role"
	"yah/internal/templates"
)

func BenchmarkPromptAssemblyStaticAndDynamic(b *testing.B) {
	cases := []struct {
		name  string
		files map[string]string
		packs []string
	}{
		{
			name: "zero_pack_cli",
			files: map[string]string{
				"go.mod": "module example.com/cli\n\ngo 1.24\n",
			},
		},
		{
			name: "single_pack_frontend",
			files: map[string]string{
				"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
				"DESIGN.md":    "# Design\n",
			},
		},
		{
			name: "multi_pack_backend_frontend",
			files: map[string]string{
				"package.json": `{"dependencies":{"react":"^19.0.0","@nestjs/core":"^10.0.0"}}`,
				"DESIGN.md":    "# Design\n",
			},
			packs: []string{"backend", "frontend"},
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

			hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
			if err := RegisterAll(hctx, templates.ReadDoc); err != nil {
				b.Fatal(err)
			}
			ctx := context.Background()

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ev := &core.PromptEvent{
					Role:   "builder",
					Slug:   "csv-export",
					Branch: "feature/csv-export",
					Root:   dir,
					Packs:  tc.packs,
					Task:   "Build CSV",
				}
				ev.AddDynamic("session-header", 10, "Header")
				if _, _, _, err := role.AssemblePrompt(ctx, hctx, ev, false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkReviewPolicyRepeatedRejection(b *testing.B) {
	prev := []string{
		"spec md n нет обработки пустого списка в файле csv go n",
		"standards n пропущена валидация входных параметров на границе",
	}
	curr := []string{
		"spec md n нет обработки пустого списка в файле csv go n",
		"standards n отсутствует валидация входных параметров на границе",
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = IsRepeatedRejection(prev, curr)
	}
}
