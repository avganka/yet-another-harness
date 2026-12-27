package slop

import "testing"

func TestScanTextCleanAndSlop(t *testing.T) {
	clean := "Функция экспортирует таблицу заказов в CSV с экранированием кавычек.\n"
	if got := ScanText(clean); len(got) != 0 {
		t.Fatalf("expected clean text, got %+v", got)
	}
	slopText := "Вот вариант решения:\nВ современном мире стоит отметить, что это бесшовный подход.\nIt is worth noting that this is a game-changer.\n"
	got := ScanText(slopText)
	if len(got) < 4 {
		t.Fatalf("expected >=4 slop findings, got %+v", got)
	}
}
