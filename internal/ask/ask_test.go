package ask

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestAskAndConfirmPassDataAsArgv(t *testing.T) {
	var capturedScript string
	var capturedArgv []string
	runner := func(_ context.Context, script string, argv ...string) (string, error) {
		capturedScript = script
		capturedArgv = append([]string(nil), argv...)
		return "1. Вариант А (рекомендую)", nil
	}

	ans, err := Question(context.Background(), runner, `Как хранить "секрет"?`, []string{"Вариант А", "Вариант Б"})
	if err != nil {
		t.Fatalf("Question failed: %v", err)
	}
	if ans != "1. Вариант А (рекомендую)" {
		t.Fatalf("unexpected answer: %q", ans)
	}
	if strings.Contains(capturedScript, "секрет") {
		t.Fatalf("user data must never be interpolated into AppleScript source")
	}
	wantArgv := []string{`Как хранить "секрет"?`, "1. Вариант А (рекомендую)", "2. Вариант Б"}
	if !reflect.DeepEqual(capturedArgv, wantArgv) {
		t.Fatalf("got argv %v, want %v", capturedArgv, wantArgv)
	}

	confirmRunner := func(_ context.Context, _ string, argv ...string) (string, error) {
		if !strings.Contains(argv[0], "demo") || !strings.Contains(argv[0], "abc123") {
			t.Fatalf("unexpected confirm prompt: %v", argv)
		}
		return "unexpected", nil
	}
	choice, err := Confirm(context.Background(), confirmRunner, "finish", "demo", "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if choice != "later" {
		t.Fatalf("unknown button return must map to later, got %q", choice)
	}
}
