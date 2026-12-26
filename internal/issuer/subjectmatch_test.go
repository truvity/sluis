package issuer

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestLogSubjectMatch(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ provider, subject, id, want string }{
		"equal":      {"google", "SUBJECT-1", "SUBJECT-1", "match=equal"},
		"different":  {"google", "SUBJECT-1", "ID-2", "match=different"},
		"no id":      {"google", "SUBJECT-1", "", ""},
		"no subject": {"google", "", "ID-2", ""},
		"not google": {"entra", "SUBJECT-1", "ID-2", ""},
	} {
		var out bytes.Buffer
		logSubjectMatch(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), c.provider, c.subject, c.id)
		got := out.String()
		if (c.want == "" && got != "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: logged %q, want %q", name, got, c.want)
		}
		if strings.Contains(got, "SUBJECT-1") || strings.Contains(got, "ID-2") {
			t.Errorf("%s: a value was logged: %q", name, got)
		}
	}
}
