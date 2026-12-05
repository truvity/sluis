package jsondoc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every committed JSON source of the local installation is in the one layout: read and written again, it is unchanged.
func TestTheCommittedSourcesRoundTrip(t *testing.T) {
	files, err := filepath.Glob("../../../tests/installations/local/config/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no sources: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // a file of the repository
		if err != nil {
			t.Fatal(err)
		}
		v, err := Parse(b)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if got := Marshal(v); string(got) != string(b) {
			t.Errorf("%s is not in the layout jsondoc writes", filepath.Base(f))
		}
	}
}

func TestParseKeepsOrderAndRefusesWhatTwoReadersReadTwoWays(t *testing.T) {
	v, err := Parse([]byte(`{"b": 1.50, "a": [true, null, "x<y&z"], "c": {}}`))
	if err != nil {
		t.Fatal(err)
	}
	o := v.(*Object)
	o.Set("a", Array{})
	o.Set("d", "new")
	want := "{\n  \"b\": 1.50,\n  \"a\": [],\n  \"c\": {},\n  \"d\": \"new\"\n}\n"
	if got := string(Marshal(o)); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if got, _ := Parse([]byte(`["x<y&z"]`)); !strings.Contains(string(Marshal(got)), `"x<y&z"`) {
		t.Error("an HTML escape was written")
	}
	for name, src := range map[string]string{
		"a key twice":     `{"a": 1, "a": 2}`,
		"a trailing item": `{} {}`,
		"not JSON":        `{"a": }`,
		"unclosed":        `{"a": [1`,
	} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}
