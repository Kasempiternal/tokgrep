package lang

import (
	"strings"
	"testing"
)

func TestIndentScopesPythonRubyAndYAML(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		src      string
		wantName string
		wantEnd  int
	}{
		{
			name:     "python multiline signature",
			file:     "app.py",
			src:      "def multi(\n    a: int,\n    b: str,\n) -> int:\n    return a\n\ndef after():\n    pass\n",
			wantName: "multi",
			wantEnd:  5,
		},
		{
			name:     "python triple-quoted unbalanced paren in default",
			file:     "app.py",
			src:      "def multi(\n    a: int,\n    b: str = \"\"\"hello\n    (unbalanced\"\"\",\n) -> None:\n    print(a, b)\n\ndef after():\n    pass\n",
			wantName: "multi",
			wantEnd:  6,
		},
		{
			name:     "ruby def must not swallow next def",
			file:     "app.rb",
			src:      "def foo(x)\n  puts x\nend\n\ndef bar(y)\n  puts y\nend\n",
			wantName: "foo",
			wantEnd:  2,
		},
		{
			name:     "yaml scalar key must not swallow next key",
			file:     "ci.yaml",
			src:      "name: my-app\nversion: 1.0\njobs:\n  build:\n    runs-on: ubuntu\n",
			wantName: "name",
			wantEnd:  1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			syms := ExtractSymbols(tc.file, strings.Split(strings.TrimSuffix(tc.src, "\n"), "\n"))
			if len(syms) == 0 || syms[0].Name != tc.wantName || syms[0].EndLine != tc.wantEnd {
				t.Fatalf("got syms=%+v, want first=(%q, end=%d)", syms, tc.wantName, tc.wantEnd)
			}
		})
	}
}
