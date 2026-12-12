package render

import (
	"strings"
	"testing"
)

func TestJoinListLines(t *testing.T) {
	in := strings.Join([]string{
		"- first item",
		"  goes on here",
		"- second, hard break  ",
		"  stays",
		"  1. nested",
		"     continued",
		"",
		"a paragraph",
		"stays apart",
		"```",
		"- code",
		"  not joined",
		"```",
		"* last",
		"## heading",
	}, "\n")
	want := strings.Join([]string{
		"- first item goes on here",
		"- second, hard break  ",
		"  stays",
		"  1. nested continued",
		"",
		"a paragraph",
		"stays apart",
		"```",
		"- code",
		"  not joined",
		"```",
		"* last",
		"## heading",
	}, "\n")
	if got := joinListLines(in); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// A list item written over two lines is one line when there is room, the
// lines carry no padding.
func TestMarkdownWrapsListItems(t *testing.T) {
	d := Markdown("a.md", []byte("# Title\n\n- one two\n  three four\n"), "monokai", 60, false)
	plain := strings.Join(d.Plain, "\n")
	if d.Kind != "Markdown" || !strings.Contains(plain, "one two three four") || strings.Contains(plain, "# Title") {
		t.Errorf("%s:\n%s", d.Kind, plain)
	}
}
