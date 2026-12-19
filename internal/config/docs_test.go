package config_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/twoojoo/openapi-autoroute/internal/config"
	"github.com/twoojoo/openapi-autoroute/internal/spec"
)

const root = "../../"

var (
	fence = regexp.MustCompile("(?ms)^( *)```ya?ml([^\n]*)\n(.*?)^ *```")
	label = regexp.MustCompile(`\[(\S+)\]`)
)

// TestDocs checks what the documentation tells people to write.
func TestDocs(t *testing.T) {
	files := []string{root + "README.md"}
	err := filepath.WalkDir(root+"docs", func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == "node_modules" {
			return filepath.SkipDir
		}
		if strings.HasSuffix(p, ".md") {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	checked := map[string]int{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range fence.FindAllStringSubmatch(string(b), -1) {
			text := strings.ReplaceAll("\n"+m[3], "\n"+m[1], "\n")
			kind := strings.TrimPrefix(strings.SplitN(strings.TrimSpace(text), "\n", 2)[0], "# ")
			if l := label.FindStringSubmatch(m[2]); l != nil {
				kind = l[1]
			}
			switch kind {
			case "config.yaml":
				err = parse([]byte(text))
			case "values.yaml":
				var v struct {
					Config yaml.Node `yaml:"config"`
				}
				if err = yaml.Unmarshal([]byte(text), &v); err == nil && !v.Config.IsZero() {
					b, _ := yaml.Marshal(&v.Config)
					err = parse(b)
				}
			case "openapi.yaml":
				var d *spec.Document
				if d, err = spec.Parse([]byte(text)); err == nil && len(d.Warnings) > 0 {
					t.Errorf("%s: %v in\n%s", f, d.Warnings, text)
				}
			default:
				continue
			}
			checked[kind]++
			if err != nil {
				t.Errorf("%s: %v in\n%s", f, err, text)
			}
		}
	}
	if checked["config.yaml"] < 20 || checked["openapi.yaml"] < 5 || checked["values.yaml"] < 2 {
		t.Errorf("too few blocks found, is the search broken? %v", checked)
	}
}

// parse fills in what an excerpt leaves out.
func parse(b []byte) error {
	var c map[string]any
	if err := yaml.Unmarshal(b, &c); err != nil {
		return err
	}
	fill := func(m map[string]any, k string, v any) map[string]any {
		if m[k] == nil {
			m[k] = v
		}
		in, _ := m[k].(map[string]any)
		return in
	}
	d := fill(c, "defaults", map[string]any{})
	fill(d, "parentRefs", []any{map[string]any{"name": "public"}})
	fill(d, "hostnames", []any{"api.example.com"})
	fill(c, "services", []any{map[string]any{"name": "orders"}})
	for _, s := range c["services"].([]any) {
		s := s.(map[string]any)
		fill(s, "namespace", "shop")
		fill(s, "port", 80)
		fill(s, "spec", map[string]any{"path": "/openapi.json"})
	}
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	_, err = config.Parse(b)
	return err
}

func TestExamples(t *testing.T) {
	files, _ := filepath.Glob(root + "examples/*.yaml")
	if len(files) == 0 {
		t.Fatal("none found")
	}
	for _, f := range files {
		if _, err := config.Load(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	values, _ := filepath.Glob(root + "examples/quickstart/values*.yaml")
	for _, f := range values {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var v struct{ Config yaml.Node }
		if err := yaml.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		b, _ = yaml.Marshal(&v.Config)
		if _, err := config.Parse(b); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// TestReferenceIsComplete looks for every field of the configuration and
// every metric in its table.
func TestReferenceIsComplete(t *testing.T) {
	read := func(f string) string {
		b, err := os.ReadFile(root + f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ref := read("docs/reference/configuration.md")
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(x reflect.Type) {
		for x.Kind() == reflect.Pointer || x.Kind() == reflect.Slice || x.Kind() == reflect.Map {
			x = x.Elem()
		}
		if x.Kind() != reflect.Struct || seen[x] {
			return
		}
		seen[x] = true
		for i := range x.NumField() {
			name, _, _ := strings.Cut(x.Field(i).Tag.Get("yaml"), ",")
			if name != "" && !regexp.MustCompile("`([a-z]+\\.)?"+name+"[`.:]").MatchString(ref) {
				t.Errorf("%s.%s is not in the reference", x.Name(), name)
			}
			walk(x.Field(i).Type)
		}
	}
	walk(reflect.TypeFor[config.Config]())

	metrics := read("docs/operate/monitoring.md")
	for _, m := range regexp.MustCompile(`(?:gauge|counter)\("(\w+)"|Name: "(\w+)"`).FindAllStringSubmatch(read("internal/server/server.go"), -1) {
		if name := "`autoroute_" + m[1] + m[2] + "`"; !strings.Contains(metrics, name) {
			t.Errorf("%s is not in the monitoring page", name)
		}
	}
}
