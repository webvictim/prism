package egress

import (
	"net/http"
	"testing"
)

func TestWorkspaceSurvivesAHeader(t *testing.T) {
	for path, wire := range map[string]string{
		"/Users/jo/git/prism":  "/Users/jo/git/prism",
		"/Users/jo/my project": "/Users/jo/my project",
		"/x/проект":            "/x/%D0%BF%D1%80%D0%BE%D0%B5%D0%BA%D1%82",
		"/Users/José":          "/Users/Jos%C3%A9",
		"/x/100%25":            "/x/100%2525",
		"/x/a\nb":              "/x/a%0Ab",
		"":                     "",
	} {
		got := EncodeWorkspace(path)
		if got != wire {
			t.Errorf("EncodeWorkspace(%q) = %q, want %q", path, got, wire)
		}
		if back := Workspace(http.Header{WorkspaceHeader: {got}}); back != path {
			t.Errorf("%q came back as %q", path, back)
		}
	}
	// A session started by a prism that didn't encode.
	if got := Workspace(http.Header{WorkspaceHeader: {"/x/100% done"}}); got != "/x/100% done" {
		t.Errorf("a plain path was read as %q", got)
	}
}
