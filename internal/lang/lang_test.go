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

func TestExtractTopSymbolNamesAndQuickDefParity(t *testing.T) {
	samples := map[string]string{
		"a.go":    "package p\n// func Commented() {}\ntype Foo struct{}\nfunc Bar() {\n\treturn\n}\n",
		"b.py":    "# def ignored():\nclass Svc:\n    async def run(self):\n        return 1\n",
		"c.ts":    "/* class Ignored {} */\nexport interface Cfg {}\nexport const fetchItem = async () => 1\n",
		"d.md":    "# Title\n```md\n# InFence\n```\n## RealSec\n",
		"e.swift": "struct Model {\n    func load() {}\n}\n",
	}
	for file, src := range samples {
		lines := strings.Split(src, "\n")
		syms := ExtractSymbols(file, lines)
		var wantTop []string
		for _, s := range syms {
			if s.Depth <= 4 || s.Kind == "class" || s.Kind == "type" || s.Kind == "func" || s.Kind == "h1" || s.Kind == "h2" {
				wantTop = append(wantTop, s.Name)
				if len(wantTop) >= 6 {
					break
				}
			}
		}
		gotTop, gotLines := ExtractTopSymbolNames(file, []byte(src), 6)
		if gotLines != len(lines) || strings.Join(gotTop, ",") != strings.Join(wantTop, ",") {
			t.Fatalf("%s: got top=%v lines=%d, want top=%v lines=%d", file, gotTop, gotLines, wantTop, len(lines))
		}
		for _, s := range syms {
			if !IsQuickDefLine(file, lines[s.StartLine-1]) {
				t.Fatalf("%s L%d: IsQuickDefLine missed symbol %q", file, s.StartLine, s.Name)
			}
		}
	}
}

func buildBenchTSSample() []byte {
	var sb strings.Builder
	for i := 0; i < 80; i++ {
		sb.WriteString("  const val = computeSomething(alpha, beta, gamma);\n")
		sb.WriteString("  if (checkCondition(val)) { logEvent(val); }\n")
	}
	sb.WriteString("export interface ServiceConfig { host: string; }\n")
	sb.WriteString("export class DataRouter {\n  handleRequest(req: Req): Resp {\n    return run(req);\n  }\n}\n")
	sb.WriteString("export const dispatch = async (x: number) => run(x);\n")
	return []byte(sb.String())
}

func BenchmarkExtractTopSymbolNamesTS(b *testing.B) {
	data := buildBenchTSSample()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		top, _ := ExtractTopSymbolNames("src/router.ts", data, 6)
		if len(top) < 4 {
			b.Fatalf("expected >=4 symbols, got %v", top)
		}
	}
}

func BenchmarkExtractSymbolsSplitTS(b *testing.B) {
	data := buildBenchTSSample()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lines := strings.Split(string(data), "\n")
		syms := ExtractSymbols("src/router.ts", lines)
		if len(syms) < 4 {
			b.Fatalf("expected >=4 symbols, got %v", syms)
		}
	}
}
