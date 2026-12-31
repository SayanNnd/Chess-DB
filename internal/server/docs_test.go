package server

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func readDocs(t *testing.T) string {
	t.Helper()
	page, err := os.ReadFile("web/docs.html")
	if err != nil {
		t.Fatal(err)
	}
	return string(page)
}

func matches(text, pattern string) (found []string) {
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
		found = append(found, strings.Join(m[1:], " "))
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func TestDocsNameEveryRoute(t *testing.T) {
	page := readDocs(t)
	var want []string
	for route := range (handler{}).programRoutes() {
		want = append(want, route)
	}
	slices.Sort(want)
	if got := matches(page, `data-route="([^"]+)"`); !slices.Equal(got, want) {
		t.Errorf("docs.html describes %q, the API has %q", got, want)
	}
	ids := matches(page, ` id="([^"]+)"`)
	for _, link := range matches(page, `href="#([^"]+)"`) {
		if !slices.Contains(ids, link) {
			t.Errorf("nothing has the id %s", link)
		}
	}
}

// Every code in the source is in the table, with its status, and the table has
// no others.
func TestDocsNameEveryCode(t *testing.T) {
	want := map[string]bool{}
	for status, code := range codes {
		want[fmt.Sprint(status, " ", code)] = true
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if of, ok := lit.Type.(*ast.Ident); !ok || of.Name != "Error" {
				return true
			}
			var status, code string
			for _, field := range lit.Elts {
				kv := field.(*ast.KeyValueExpr)
				switch v := kv.Value.(type) {
				case *ast.SelectorExpr:
					if kv.Key.(*ast.Ident).Name == "Status" {
						status = v.Sel.Name
					}
				case *ast.BasicLit:
					if kv.Key.(*ast.Ident).Name == "Code" {
						code, _ = strconv.Unquote(v.Value)
					}
				}
			}
			if code != "" {
				number := map[string]int{"StatusUnauthorized": 401, "StatusForbidden": 403, "StatusConflict": 409,
					"StatusRequestEntityTooLarge": 413, "StatusTooManyRequests": 429, "StatusServiceUnavailable": 503}[status]
				want[fmt.Sprint(number, " ", code)] = true
			}
			return true
		})
	}
	got := map[string]bool{}
	for _, row := range matches(readDocs(t), `<tr><td><code>(\d[\d, ]*)</code></td><td><code>(\w+)</code>`) {
		at := strings.LastIndex(row, " ")
		for status := range strings.SplitSeq(row[:at], ", ") {
			got[status+row[at:]] = true
		}
	}
	for code := range want {
		if !got[code] {
			t.Errorf("docs.html lacks %s", code)
		}
	}
	for code := range got {
		if !want[code] {
			t.Errorf("docs.html has %s, the server does not", code)
		}
	}
}

func TestDocsLimits(t *testing.T) {
	page := readDocs(t)
	l := DefaultLimits
	for _, want := range []string{
		fmt.Sprintf("%d a minute for each account", l.Requests), fmt.Sprintf("%d in 24 hours for each account", l.UserGames),
		fmt.Sprintf("<td>%d in 24 hours</td>", l.BigGames), fmt.Sprintf("%d,%03d games in 24 hours", l.ServerGames/1000, l.ServerGames%1000),
		fmt.Sprintf("%d MiB in %d storages", l.AccountBytes>>20, l.Storages), fmt.Sprintf("<td>One file</td><td>%d MiB</td>", MaxFileBytes>>20),
		fmt.Sprintf("<td>One database</td><td>%d MiB</td>", maxDatabaseBytes>>20), fmt.Sprintf("%d KiB of changes", maxCommitBytes>>10),
		fmt.Sprintf("%d KiB after compression", directBytes>>10), fmt.Sprintf("%.0f seconds", sqlTime.Seconds()),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("docs.html does not say %q", want)
		}
	}
}

// TestDocsExamples runs what a reader copies, in the order of the page: all of
// one language in one program, and the programs that stand alone.
func TestDocsExamples(t *testing.T) {
	if testing.Short() {
		t.Skip("starts other programs")
	}
	type example struct{ kind, text string }
	examples := map[string][]example{}
	blocks := regexp.MustCompile(`(?s)<div class="examples"[^>]*?( data-\w+)?>\n(.*?)\n</div>`)
	block := regexp.MustCompile(`(?s)<pre data-lang="(\w+)" [^>]*>(.*?)</pre>`)
	for _, m := range blocks.FindAllStringSubmatch(readDocs(t), -1) {
		for _, p := range block.FindAllStringSubmatch(m[2], -1) {
			examples[p[1]] = append(examples[p[1]], example{strings.TrimSpace(m[1]), html.UnescapeString(p[2])})
		}
	}
	module, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	for _, x := range []struct {
		language, tool, file string
		join                 func(setup string, rest []string) string
	}{
		{"bash", "bash", "all.sh", func(setup string, rest []string) string {
			// The key comes from the environment, and an error must stop the script.
			setup = regexp.MustCompile(`(?m)^export .*$`).ReplaceAllString(setup, "")
			script := strings.Join(append([]string{setup}, rest...), "\necho\n")
			missing := "curl -i "
			return "set -e\ncurl() { command curl -sS --fail-with-body \"$@\"; }\n" + strings.Replace(script, missing, "command curl -sSi ", 1)
		}},
		{"javascript", "node", "all.mjs", func(setup string, rest []string) string {
			return inBlocks(setup, rest, `(?m)^import .*\n`, "{\n%s\n}\n", "")
		}},
		{"python", "python", "all.py", func(setup string, rest []string) string {
			return strings.Join(append([]string{setup}, rest...), "\n\n")
		}},
		{"go", "go", "all.go", func(setup string, rest []string) string {
			setup = strings.TrimSuffix(strings.TrimSpace(setup), "}")
			setup = strings.Replace(setup, `import (`, "import (\n\t\"encoding/json\"\n\t\"errors\"\n\t\"io\"\n\t\"net/http\"\n\t\"strings\"", 1)
			return inBlocks(setup, rest, "", "func() {\n%s\n}()\n", "}")
		}},
	} {
		t.Run(x.language, func(t *testing.T) {
			if _, err := exec.LookPath(x.tool); err != nil {
				t.Skip(x.tool + " is not installed")
			}
			if x.tool == "bash" && runtime.GOOS == "windows" {
				if name, _ := exec.Command("bash", "-c", "uname -o").Output(); strings.TrimSpace(string(name)) != "Msys" {
					t.Skip("this bash is another system, with its own localhost")
				}
			}
			var setup string
			var rest, alone []string
			for _, e := range examples[x.language] {
				switch e.kind {
				case "data-setup":
					setup = e.text
				case "data-program":
					alone = append(alone, e.text)
				default:
					rest = append(rest, e.text)
				}
			}
			if setup == "" || len(rest) < 13 || len(alone) != 1 {
				t.Fatalf("found %d examples and %d programs", len(rest), len(alone))
			}
			e := linked(t)
			path, _ := e.create("docs")
			key := e.apiKey(path)
			dir := t.TempDir()
			for name, data := range map[string][]byte{"italian.pgn": []byte("1. e4 e5 2. Nf3 Nc6 3. Bc4"), "book.bin": noise(20 << 10)} {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, sdk := range []string{"js/chessdb.mjs", "python/chessdb.py"} {
				data, err := os.ReadFile("../../sdk/" + sdk)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, filepath.Base(sdk)), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for i, program := range append([]string{x.join(setup, rest)}, alone...) {
				program = strings.ReplaceAll(program, "http://127.0.0.1:8347", e.web.URL)
				file := filepath.Join(dir, fmt.Sprint(i, x.file))
				if err := os.WriteFile(file, []byte(program), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command(x.tool, filepath.Base(file))
				if x.tool == "go" {
					bin := filepath.Join(dir, fmt.Sprint(i, "all.exe"))
					build := exec.Command("go", "build", "-o", bin, file)
					build.Dir = module
					if out, err := build.CombinedOutput(); err != nil {
						t.Fatalf("%v\n%s\n%s", err, out, program)
					}
					cmd = exec.Command(bin)
				}
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "CHESSDB_API_KEY="+key, "PYTHONDONTWRITEBYTECODE=1", "PYTHONUTF8=1")
				var errs bytes.Buffer
				cmd.Stderr = &errs
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%v\n%s\n%s", err, out, cmp.Or(errs.String(), program))
				}
				t.Logf("%s", out)
				for _, want := range [][]string{{"Ruy Lopez", "C60", "openings", "italian.pgn", "Nf3"}, {"Ada"}}[i] {
					if !bytes.Contains(out, []byte(want)) && !(x.tool == "bash" && want == "Nf3") {
						t.Errorf("the output lacks %q", want)
					}
				}
			}
			e.call(key, "GET", "/files", nil, http.StatusOK, "book.bin", "ada-max.pgn")
			if left := e.call(key, "GET", "/files", nil, http.StatusOK); strings.Contains(left, "italian.pgn") {
				t.Error("the example did not delete its file")
			}
			for _, name := range []string{"backup.sqlite"} {
				if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !bytes.HasPrefix(data, []byte("SQLite format 3")) {
					t.Errorf("%s: %v", name, err)
				}
			}
		})
	}
}

// inBlocks puts each example in a scope of its own after the setup, and what
// matches top once at the start.
func inBlocks(setup string, rest []string, top, scope, end string) string {
	var head []string
	for i, text := range rest {
		if top != "" {
			re := regexp.MustCompile(top)
			for _, line := range re.FindAllString(text, -1) {
				if !slices.Contains(head, line) {
					head = append(head, line)
				}
			}
			text = re.ReplaceAllString(text, "")
		}
		rest[i] = fmt.Sprintf(scope, text)
	}
	return strings.Join(head, "") + setup + "\n" + strings.Join(rest, "") + end
}
