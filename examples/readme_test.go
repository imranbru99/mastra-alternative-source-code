package examples

import (
	"os"
	"strings"
	"testing"
)

// The programs in the README are the ones that are compiled here.
func TestReadme(t *testing.T) {
	text, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"hello", "refund"} {
		code, err := os.ReadFile(name + "/main.go")
		if err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(string(code), "\npackage main")
		if !strings.Contains(string(text), "```go\npackage main"+body+"```") {
			t.Errorf("the README does not show examples/%s/main.go as it is", name)
		}
	}
}
