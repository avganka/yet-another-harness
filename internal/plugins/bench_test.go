package plugins

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/role"
	"github.com/alexkalmuk/ai-harness/internal/templates"
)

func BenchmarkPromptAssemblyStaticAndDynamic(b *testing.B) {
	dir := b.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"dependencies":{"react":"^19.0.0"}}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "DESIGN.md"), []byte("# Design\n"), 0o644)

	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := RegisterAll(hctx, templates.ReadDoc); err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ev := &core.PromptEvent{Role: "builder", Slug: "csv-export", Branch: "feature/csv-export", Root: dir, Task: "Build CSV"}
		ev.AddDynamic("session-header", 10, "Header")
		if _, _, _, err := role.AssemblePrompt(ctx, hctx, ev, false); err != nil {
			b.Fatal(err)
		}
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
