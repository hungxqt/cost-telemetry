package cost

import "testing"

func TestNormalizeTags(t *testing.T) {
	cases := map[string]string{
		"":                                      `{}`,
		`{}`:                                    `{}`,
		`{"b":"2","a":"1"}`:                     `{"a":"1","b":"2"}`,
		`{"user_project":null,"user_team":"x"}`: `{"user_team":"x"}`,
		`{"k":""}`:                              `{}`,
	}
	for in, want := range cases {
		got, err := NormalizeTags(in)
		if err != nil || string(got) != want {
			t.Errorf("NormalizeTags(%q) = %s, %v; want %s", in, got, err, want)
		}
	}
	if _, err := NormalizeTags(`not json`); err == nil {
		t.Error("invalid JSON must fail")
	}
}
