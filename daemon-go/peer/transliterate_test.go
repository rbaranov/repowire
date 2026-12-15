package peer

import "testing"

func TestDisplayNameKeepsCyrillicTitlesApart(t *testing.T) {
	for title, want := range map[string]string{
		"Claude: выбор оркестратора сессий": "claude-vybor-orkestratora-sessii",
		"Uniqore/mac: экспорт PDF бледный":  "uniqore-mac-eksport-pdf-blednyi",
		"Щётка Ёж Юла Объём":                "shchetka-ezh-iula-obem",
		"Қазақша әріптер":                   "qazaqsha-aripter",
		"plain-title_1.0":                   "plain-title_1.0",
		"日本語":                               "peer",
	} {
		if got := string(NormalizeDisplayName(title)); got != want {
			t.Errorf("NormalizeDisplayName(%q) = %q, want %q", title, got, want)
		}
	}
	if got := sanitizeFolder("Проект Альфа"); got != "Proekt-Alfa" {
		t.Errorf("sanitizeFolder = %q", got)
	}
}
