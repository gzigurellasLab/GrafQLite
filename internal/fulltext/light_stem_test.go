package fulltext

import "testing"

func TestLocalizedLightStemmingBranches(t *testing.T) {
	cases := []struct {
		name string
		stem func(string) string
		in   string
		want string
	}{
		{"german ern", germanLightStem, "kindern", "kind"},
		{"german suffix", germanLightStem, "gutes", "gut"},
		{"german s", germanLightStem, "tags", "tag"},
		{"german final e", germanLightStem, "katze", "katz"},
		{"german est", germanLightStem, "kleinest", "klein"},
		{"german st", germanLightStem, "kunst", "kun"},
		{"german invalid s ending", germanLightStem, "haus", "haus"},
		{"french issement", frenchLightStem, "finissements", "fini"},
		{"french short issant", frenchLightStem, "agissant", "agissant"},
		{"french x", frenchLightStem, "chevaux", "cheval"},
		{"french short x", frenchLightStem, "prix", "pri"},
		{"french plural s", frenchLightStem, "amis", "ami"},
		{"french ement", frenchLightStem, "nationalement", "national"},
		{"french issant", frenchLightStem, "finissant", "fini"},
		{"french ation", frenchLightStem, "organisation", "organis"},
		{"french ition", frenchLightStem, "répétition", "répét"},
		{"french double", frenchLightStem, "fille", "fill"},
		{"italian ie", italianLightStem, "veloci", "veloc"},
		{"italian ai", italianLightStem, "parlai", "parla"},
		{"italian short", italianLightStem, "cane", "cane"},
		{"italian ie ending", italianLightStem, "figlie", "figl"},
		{"italian ordinary i", italianLightStem, "chiavi", "chiav"},
		{"italian ordinary a", italianLightStem, "ragazza", "ragazz"},
		{"italian ordinary o", italianLightStem, "buonissimo", "buonissim"},
		{"italian default", italianLightStem, "computer", "computer"},
		{"spanish eses", spanishLightStem, "meses", "mes"},
		{"spanish ces", spanishLightStem, "luces", "luz"},
		{"spanish vowel", spanishLightStem, "perros", "perr"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.stem(tc.in); got != tc.want {
				t.Fatalf("%s(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
			}
		})
	}
}

func TestFrenchLightNormalizationBranches(t *testing.T) {
	cases := map[string]string{
		"folie":   "fol",
		"hiver":   "hive",
		"route":   "rout",
		"matinee": "matin",
		"appell":  "appel",
	}
	for in, want := range cases {
		if got := frenchLightNorm(in); got != want {
			t.Fatalf("frenchLightNorm(%q) = %q, want %q", in, got, want)
		}
	}
}
