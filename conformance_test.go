//go:build conformance

package wasminterpreter_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	wasminterpreter "github.com/Trysac/u403-wasm-interpreter"
)

// specValue is a value of the wast2json format: floats are the decimal reading of their bits.
type specValue struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type specAction struct {
	Type   string      `json:"type"`
	Module string      `json:"module"`
	Field  string      `json:"field"`
	Args   []specValue `json:"args"`
}

type specCommand struct {
	Type       string      `json:"type"`
	Line       int         `json:"line"`
	Name       string      `json:"name"`
	As         string      `json:"as"`
	Filename   string      `json:"filename"`
	ModuleType string      `json:"module_type"`
	Text       string      `json:"text"`
	Action     specAction  `json:"action"`
	Expected   []specValue `json:"expected"`
}

func (v specValue) decode() (wasminterpreter.Value, error) {
	bits := 64
	if v.Type == "i32" || v.Type == "f32" {
		bits = 32
	}
	n, err := strconv.ParseUint(v.Value, 10, bits)
	if err != nil {
		return wasminterpreter.Value{}, err
	}
	switch v.Type {
	case "i32":
		return wasminterpreter.I32(int32(uint32(n))), nil
	case "i64":
		return wasminterpreter.I64(int64(n)), nil
	case "f32":
		return wasminterpreter.F32(math.Float32frombits(uint32(n))), nil
	case "f64":
		return wasminterpreter.F64(math.Float64frombits(n)), nil
	}
	return wasminterpreter.Value{}, fmt.Errorf("unknown value type %q", v.Type)
}

// matches compares bit by bit, so -0 and the payload of a NaN count.
func (v specValue) matches(got wasminterpreter.Value) bool {
	if got.Typ.String() != v.Type {
		return false
	}
	f32, f64 := math.Float32bits(got.F32), math.Float64bits(got.F64)
	switch v.Value {
	case "nan:canonical":
		return v.Type == "f32" && f32&0x7fffffff == 0x7fc00000 ||
			v.Type == "f64" && f64&0x7fffffffffffffff == 0x7ff8000000000000
	case "nan:arithmetic":
		return v.Type == "f32" && f32&0x7fc00000 == 0x7fc00000 ||
			v.Type == "f64" && f64&0x7ff8000000000000 == 0x7ff8000000000000
	}
	want, err := v.decode()
	if err != nil {
		return false
	}
	return got.I32 == want.I32 && got.I64 == want.I64 &&
		f32 == math.Float32bits(want.F32) && f64 == math.Float64bits(want.F64)
}

// specRun holds the state of one .wast script.
type specRun struct {
	dir        string
	current    *wasminterpreter.Instance
	named      map[string]*wasminterpreter.Instance
	registered map[string]map[string]wasminterpreter.HostFunc
	exports    map[*wasminterpreter.Instance][]string
}

func newSpecRun(dir string) *specRun {
	none := func(*wasminterpreter.Instance, []wasminterpreter.Value) ([]wasminterpreter.Value, error) {
		return nil, nil
	}
	spectest := map[string]wasminterpreter.HostFunc{}
	for _, name := range []string{"print", "print_i32", "print_i32_f32", "print_f64_f64", "print_f32", "print_f64"} {
		spectest[name] = none
	}
	return &specRun{
		dir:        dir,
		named:      map[string]*wasminterpreter.Instance{},
		registered: map[string]map[string]wasminterpreter.HostFunc{"spectest": spectest},
		exports:    map[*wasminterpreter.Instance][]string{},
	}
}

func (r *specRun) load(file string) (*wasminterpreter.Instance, error) {
	wasm, err := os.ReadFile(filepath.Join(r.dir, file))
	if err != nil {
		return nil, err
	}
	cfg := wasminterpreter.DefaultConfig()
	cfg.MaxMemoryPages = 1024 // memory_grow.wast grows to 803 pages
	mod, err := wasminterpreter.Compile(wasm, cfg)
	if err != nil {
		return nil, err
	}
	inst, err := wasminterpreter.Instantiate(mod, r.registered)
	if err != nil {
		return nil, err
	}
	for _, e := range mod.Exports {
		if e.Kind == byte(wasminterpreter.ImportKindFunc) {
			r.exports[inst] = append(r.exports[inst], e.Name)
		}
	}
	return inst, nil
}

func (r *specRun) instance(name string) *wasminterpreter.Instance {
	if name == "" {
		return r.current
	}
	return r.named[name]
}

func (r *specRun) do(a specAction) ([]wasminterpreter.Value, error) {
	inst := r.instance(a.Module)
	if inst == nil {
		return nil, errors.New("the module of this command did not load")
	}
	if a.Type == "get" {
		v, err := inst.Global(a.Field)
		return []wasminterpreter.Value{v}, err
	}
	if a.Type != "invoke" {
		return nil, fmt.Errorf("unsupported action %q", a.Type)
	}
	args := make([]wasminterpreter.Value, len(a.Args))
	for i, arg := range a.Args {
		v, err := arg.decode()
		if err != nil {
			return nil, err
		}
		args[i] = v
	}
	return inst.Call(a.Field, args...)
}

// step runs one command. counted is false for commands that assert nothing about this library.
func (r *specRun) step(c specCommand) (counted bool, err error) {
	switch c.Type {
	case "module":
		inst, err := r.load(c.Filename)
		r.current = inst
		if c.Name != "" {
			r.named[c.Name] = inst
		}
		return true, err
	case "register":
		inst := r.instance(c.Name)
		if inst == nil {
			return false, nil
		}
		funcs := map[string]wasminterpreter.HostFunc{}
		for _, name := range r.exports[inst] {
			funcs[name] = func(_ *wasminterpreter.Instance, args []wasminterpreter.Value) ([]wasminterpreter.Value, error) {
				return inst.Call(name, args...)
			}
		}
		r.registered[c.As] = funcs
		return false, nil
	case "action":
		_, err := r.do(c.Action)
		return true, err
	case "assert_return":
		got, err := r.do(c.Action)
		if err != nil {
			return true, err
		}
		if len(got) != len(c.Expected) {
			return true, fmt.Errorf("got %v, want %v", got, c.Expected)
		}
		for i, want := range c.Expected {
			if !want.matches(got[i]) {
				return true, fmt.Errorf("got %v, want %v", got, c.Expected)
			}
		}
		return true, nil
	case "assert_trap", "assert_exhaustion":
		_, err := r.do(c.Action)
		if !errors.Is(err, wasminterpreter.ErrTrap) {
			return true, fmt.Errorf("want trap %q, got %v", c.Text, err)
		}
		return true, nil
	case "assert_invalid", "assert_malformed":
		if c.ModuleType == "text" {
			return false, nil // about the text format, which this library does not read
		}
		wasm, err := os.ReadFile(filepath.Join(r.dir, c.Filename))
		if err != nil {
			return true, err
		}
		if _, err := wasminterpreter.Compile(wasm, wasminterpreter.DefaultConfig()); err == nil {
			return true, fmt.Errorf("accepted a module that is wrong: %s", c.Text)
		}
		return true, nil
	case "assert_unlinkable", "assert_uninstantiable":
		if _, err := r.load(c.Filename); err == nil {
			return true, fmt.Errorf("instantiated a module that cannot be: %s", c.Text)
		}
		return true, nil
	}
	return true, fmt.Errorf("unknown command %q", c.Type)
}

func (r *specRun) safeStep(c specCommand) (counted bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			counted, err = true, fmt.Errorf("PANIC: %v", p)
		}
	}()
	return r.step(c)
}

const exclusionsFile = "testdata/conformance-exclusions.txt"

// exclusions reads the commands `script.wast:line` that are known to fail, one per line.
func exclusions(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(exclusionsFile)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			known[line] = true
		}
	}
	return known
}

// suiteDir returns the folder with the suite, preparing it in CI when nothing else has.
func suiteDir(t *testing.T) string {
	t.Helper()
	if dir := os.Getenv("WASM_SPEC_JSON_DIR"); dir != "" {
		return dir
	}
	if os.Getenv("CI") == "" && os.Getenv("FABRICA_CI") == "" {
		t.Skip("WASM_SPEC_JSON_DIR not set: run ci/conformance-setup.sh")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the pinned tools of the suite are for linux/amd64")
	}
	dir := filepath.Join(t.TempDir(), "suite")
	if out, err := exec.Command("bash", "ci/conformance-setup.sh", dir).CombinedOutput(); err != nil {
		t.Fatalf("ci/conformance-setup.sh: %v: %s", err, out)
	}
	return dir
}

// TestWastConformance runs every command of the official suite that ci/conformance-setup.sh prepared.
func TestWastConformance(t *testing.T) {
	dir := suiteDir(t)
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) < 70 {
		t.Fatalf("found %d scripts in %s, want the whole suite (%v)", len(files), dir, err)
	}
	sort.Strings(files)
	known := exclusions(t)
	total, passed, skipped := 0, 0, 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var script struct {
			Commands []specCommand `json:"commands"`
		}
		if err := json.Unmarshal(data, &script); err != nil {
			t.Fatal(err)
		}
		run := newSpecRun(dir)
		base := strings.TrimSuffix(filepath.Base(file), ".json") + ".wast"
		for _, c := range script.Commands {
			id := fmt.Sprintf("%s:%d", base, c.Line)
			counted, err := run.safeStep(c)
			switch {
			case !counted:
				if c.Type != "register" {
					skipped++
				}
				continue
			case err == nil:
				passed++
				if known[id] {
					t.Errorf("%s passes now: remove it from %s", id, exclusionsFile)
				}
			case !known[id]:
				t.Errorf("%s %s: %v", id, c.Type, err)
			}
			total++
		}
	}
	t.Logf("conformance: %d/%d commands, %d known failures, %d about the text format not run",
		passed, total, len(known), skipped)
}
