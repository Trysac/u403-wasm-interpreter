package wasminterpreter

import "fmt"

// maxPages is the size of the 32-bit address space in 64 KiB pages.
const maxPages = 65536

// valUnknown is the type of an operand in code that cannot be reached: it matches every type.
const valUnknown ValType = 0

func isValType(vt ValType) bool {
	return vt >= ValTypeF64 && vt <= ValTypeI32
}

func invalid(format string, args ...any) error {
	return newError("validation_failed", fmt.Sprintf(format, args...))
}

// moduleSpaces holds the index spaces of a module, imports first, as the specification orders them.
type moduleSpaces struct {
	module          *Module
	funcs           []uint32
	globals         []GlobalType
	importedGlobals int
	tables          int
	memories        int
}

func newModuleSpaces(m *Module) *moduleSpaces {
	s := &moduleSpaces{module: m, tables: len(m.Tables), memories: len(m.Memories)}
	for _, imp := range m.Imports {
		switch imp.Desc.Kind {
		case ImportKindFunc:
			s.funcs = append(s.funcs, imp.Desc.TypeIdx)
		case ImportKindTable:
			s.tables++
		case ImportKindMem:
			s.memories++
		case ImportKindGlobal:
			s.globals = append(s.globals, imp.Desc.Global)
		}
	}
	s.importedGlobals = len(s.globals)
	s.funcs = append(s.funcs, m.Funcs...)
	for _, g := range m.Globals {
		s.globals = append(s.globals, g.Type)
	}
	return s
}

// validateModule checks a decoded module by the rules of WebAssembly 1.0, chapter "Validation".
func validateModule(m *Module) error {
	s := newModuleSpaces(m)
	for i, ft := range m.Types {
		if len(ft.Results) > 1 {
			return invalid("type %d: invalid result arity", i)
		}
	}
	for i, typeIdx := range s.funcs {
		if int64(typeIdx) >= int64(len(m.Types)) {
			return invalid("function %d: unknown type %d", i, typeIdx)
		}
	}
	if len(m.Funcs) != len(m.Bodies) {
		return invalid("func and code section counts mismatch")
	}
	if s.memories > 1 {
		return invalid("multiple memories not allowed in MVP")
	}
	if s.tables > 1 {
		return invalid("multiple tables not allowed in MVP")
	}
	if err := validateLimits(m); err != nil {
		return err
	}
	for i, g := range m.Globals {
		if err := s.constExpr(g.Init, g.Type.ValType); err != nil {
			return fmt.Errorf("global %d: %w", i, err)
		}
	}
	if err := s.exports(); err != nil {
		return err
	}
	if err := s.segments(); err != nil {
		return err
	}
	if m.Start != nil {
		if int64(*m.Start) >= int64(len(s.funcs)) {
			return invalid("start: unknown function %d", *m.Start)
		}
		if ft := m.Types[s.funcs[*m.Start]]; len(ft.Params)+len(ft.Results) > 0 {
			return invalid("start function must take and return nothing")
		}
	}
	for i := range m.Bodies {
		if err := s.function(m.Types[m.Funcs[i]], &m.Bodies[i]); err != nil {
			return fmt.Errorf("function %d: %w", len(m.ImportFuncs)+i, err)
		}
	}
	return nil
}

func validateLimits(m *Module) error {
	memories := append([]MemType(nil), m.Memories...)
	tables := append([]TableType(nil), m.Tables...)
	for _, imp := range m.Imports {
		switch imp.Desc.Kind {
		case ImportKindMem:
			memories = append(memories, imp.Desc.Mem)
		case ImportKindTable:
			tables = append(tables, imp.Desc.Table)
		}
	}
	for _, mem := range memories {
		l := mem.Limits
		if l.Min > maxPages || l.Max != nil && *l.Max > maxPages {
			return invalid("memory size must be at most %d pages", maxPages)
		}
		if l.Max != nil && *l.Max < l.Min {
			return invalid("memory min > max")
		}
	}
	for _, tbl := range tables {
		if tbl.Limits.Max != nil && *tbl.Limits.Max < tbl.Limits.Min {
			return invalid("table min > max")
		}
	}
	return nil
}

func (s *moduleSpaces) exports() error {
	names := make(map[string]bool, len(s.module.Exports))
	for _, e := range s.module.Exports {
		if names[e.Name] {
			return invalid("duplicate export name %q", e.Name)
		}
		names[e.Name] = true
		size := 0
		switch ImportKind(e.Kind) {
		case ImportKindFunc:
			size = len(s.funcs)
		case ImportKindTable:
			size = s.tables
		case ImportKindMem:
			size = s.memories
		case ImportKindGlobal:
			size = len(s.globals)
		}
		if int64(e.Idx) >= int64(size) {
			return invalid("export %q: unknown index %d", e.Name, e.Idx)
		}
	}
	return nil
}

func (s *moduleSpaces) segments() error {
	for i, elem := range s.module.Elements {
		if int64(elem.TableIdx) >= int64(s.tables) {
			return invalid("element segment %d: unknown table", i)
		}
		if err := s.constExpr(elem.Offset, ValTypeI32); err != nil {
			return fmt.Errorf("element segment %d: %w", i, err)
		}
		for _, f := range elem.Init {
			if int64(f) >= int64(len(s.funcs)) {
				return invalid("element segment %d: unknown function %d", i, f)
			}
		}
	}
	for i, data := range s.module.Data {
		if int64(data.MemIdx) >= int64(s.memories) {
			return invalid("data segment %d: unknown memory", i)
		}
		if err := s.constExpr(data.Offset, ValTypeI32); err != nil {
			return fmt.Errorf("data segment %d: %w", i, err)
		}
	}
	return nil
}

// constExpr accepts one constant, or one imported immutable global, of type want.
func (s *moduleSpaces) constExpr(code []Instr, want ValType) error {
	if len(code) != 2 {
		return invalid("constant expression must be a single value")
	}
	var got ValType
	switch in := code[0]; in.Op {
	case 0x41:
		got = ValTypeI32
	case 0x42:
		got = ValTypeI64
	case 0x43:
		got = ValTypeF32
	case 0x44:
		got = ValTypeF64
	case 0x23:
		if int64(in.U32) >= int64(s.importedGlobals) {
			return invalid("constant expression: unknown global %d", in.U32)
		}
		if s.globals[in.U32].Mutable {
			return invalid("constant expression required: global %d is mutable", in.U32)
		}
		got = s.globals[in.U32].ValType
	default:
		return invalid("constant expression required, got opcode 0x%02x", in.Op)
	}
	if got != want {
		return invalid("constant expression has type %v, want %v", got, want)
	}
	return nil
}

// block is an open block, loop, if or function body.
type block struct {
	op          byte
	results     []ValType
	height      int
	unreachable bool
}

// label returns the types a branch to b carries: none for a loop, which it restarts.
func (b *block) label() []ValType {
	if b.op == 0x03 {
		return nil
	}
	return b.results
}

// checker follows the validation algorithm of the appendix of the specification.
type checker struct {
	spaces *moduleSpaces
	locals []ValType
	stack  []ValType
	blocks []block
}

func (s *moduleSpaces) function(ft FuncType, body *FunctionBody) error {
	c := &checker{spaces: s}
	c.locals = append(append(c.locals, ft.Params...), body.Locals...)
	c.blocks = []block{{results: ft.Results}}
	for pc := range body.Code {
		if len(c.blocks) == 0 {
			return invalid("code after the end of the function")
		}
		if err := c.instr(&body.Code[pc]); err != nil {
			return fmt.Errorf("instruction %d (0x%02x): %w", pc, body.Code[pc].Op, err)
		}
	}
	if len(c.blocks) != 0 {
		return invalid("the function has no end")
	}
	return nil
}

func (c *checker) push(types ...ValType) {
	c.stack = append(c.stack, types...)
}

func (c *checker) pop(want ValType) (ValType, error) {
	top := &c.blocks[len(c.blocks)-1]
	if len(c.stack) == top.height {
		if top.unreachable {
			return want, nil
		}
		return 0, invalid("type mismatch: the stack is empty")
	}
	got := c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
	if got == valUnknown {
		return want, nil
	}
	if want != valUnknown && got != want {
		return 0, invalid("type mismatch: got %v, want %v", got, want)
	}
	return got, nil
}

func (c *checker) popAll(want []ValType) error {
	for i := len(want) - 1; i >= 0; i-- {
		if _, err := c.pop(want[i]); err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) unreachable() {
	top := &c.blocks[len(c.blocks)-1]
	c.stack = c.stack[:top.height]
	top.unreachable = true
}

// closeBlock ends the innermost block, whose results must be all it leaves.
func (c *checker) closeBlock() (block, error) {
	top := c.blocks[len(c.blocks)-1]
	if err := c.popAll(top.results); err != nil {
		return top, err
	}
	if len(c.stack) != top.height {
		return top, invalid("type mismatch: values left on the stack")
	}
	c.blocks = c.blocks[:len(c.blocks)-1]
	return top, nil
}

func (c *checker) label(depth uint32) ([]ValType, error) {
	if int64(depth) >= int64(len(c.blocks)) {
		return nil, invalid("unknown label %d", depth)
	}
	return c.blocks[len(c.blocks)-1-int(depth)].label(), nil
}

// apply takes params and leaves results.
func (c *checker) apply(params, results []ValType) error {
	if err := c.popAll(params); err != nil {
		return err
	}
	c.push(results...)
	return nil
}

func (c *checker) instr(in *Instr) error {
	switch in.Op {
	case 0x00: // unreachable
		c.unreachable()
		return nil
	case 0x01: // nop
		return nil
	case 0x02, 0x03, 0x04, 0x05, 0x0B:
		return c.structure(in)
	case 0x0C, 0x0D, 0x0E, 0x0F:
		return c.branch(in)
	case 0x10, 0x11:
		return c.call(in)
	case 0x1A: // drop
		_, err := c.pop(valUnknown)
		return err
	case 0x1B: // select
		if _, err := c.pop(ValTypeI32); err != nil {
			return err
		}
		a, err := c.pop(valUnknown)
		if err != nil {
			return err
		}
		b, err := c.pop(a)
		if err != nil {
			return err
		}
		c.push(b)
		return nil
	case 0x20, 0x21, 0x22, 0x23, 0x24:
		return c.variable(in)
	}
	if in.Op >= 0x28 && in.Op <= 0x40 {
		return c.memory(in)
	}
	params, results, ok := numericType(in.Op)
	if !ok {
		return invalid("unknown opcode")
	}
	return c.apply(params, results)
}

func (c *checker) structure(in *Instr) error {
	switch in.Op {
	case 0x05: // else
		if c.blocks[len(c.blocks)-1].op != 0x04 {
			return invalid("else without if")
		}
		b, err := c.closeBlock()
		if err != nil {
			return err
		}
		c.blocks = append(c.blocks, block{op: 0x05, results: b.results, height: len(c.stack)})
		return nil
	case 0x0B: // end
		b, err := c.closeBlock()
		if err != nil {
			return err
		}
		if b.op == 0x04 && len(b.results) > 0 {
			return invalid("type mismatch: if with a result needs an else")
		}
		c.push(b.results...)
		return nil
	case 0x04: // if
		if _, err := c.pop(ValTypeI32); err != nil {
			return err
		}
	}
	var results []ValType
	if in.BlockType != blockTypeEmpty {
		results = []ValType{ValType(0x80 + in.BlockType)}
	}
	c.blocks = append(c.blocks, block{op: in.Op, results: results, height: len(c.stack)})
	return nil
}

func (c *checker) branch(in *Instr) error {
	switch in.Op {
	case 0x0D: // br_if
		types, err := c.label(in.U32)
		if err != nil {
			return err
		}
		if _, err := c.pop(ValTypeI32); err != nil {
			return err
		}
		return c.apply(types, types)
	case 0x0E: // br_table
		types, err := c.label(in.Default)
		if err != nil {
			return err
		}
		for _, target := range in.Targets {
			other, err := c.label(target)
			if err != nil {
				return err
			}
			if !(FuncType{Results: types}).Equal(FuncType{Results: other}) {
				return invalid("type mismatch: the targets of br_table differ")
			}
		}
		if _, err := c.pop(ValTypeI32); err != nil {
			return err
		}
		if err := c.popAll(types); err != nil {
			return err
		}
	case 0x0C: // br
		types, err := c.label(in.U32)
		if err != nil {
			return err
		}
		if err := c.popAll(types); err != nil {
			return err
		}
	case 0x0F: // return
		if err := c.popAll(c.blocks[0].results); err != nil {
			return err
		}
	}
	c.unreachable()
	return nil
}

func (c *checker) call(in *Instr) error {
	typeIdx := in.U32
	if in.Op == 0x10 { // call
		if int64(in.U32) >= int64(len(c.spaces.funcs)) {
			return invalid("unknown function %d", in.U32)
		}
		typeIdx = c.spaces.funcs[in.U32]
	} else { // call_indirect
		if c.spaces.tables == 0 {
			return invalid("unknown table 0")
		}
		if int64(typeIdx) >= int64(len(c.spaces.module.Types)) {
			return invalid("unknown type %d", typeIdx)
		}
		if _, err := c.pop(ValTypeI32); err != nil {
			return err
		}
	}
	ft := c.spaces.module.Types[typeIdx]
	return c.apply(ft.Params, ft.Results)
}

func (c *checker) variable(in *Instr) error {
	if in.Op >= 0x23 { // global.get, global.set
		if int64(in.U32) >= int64(len(c.spaces.globals)) {
			return invalid("unknown global %d", in.U32)
		}
		g := c.spaces.globals[in.U32]
		if in.Op == 0x23 {
			c.push(g.ValType)
			return nil
		}
		if !g.Mutable {
			return invalid("global %d is immutable", in.U32)
		}
		_, err := c.pop(g.ValType)
		return err
	}
	if int64(in.U32) >= int64(len(c.locals)) {
		return invalid("unknown local %d", in.U32)
	}
	t := c.locals[in.U32]
	if in.Op != 0x20 { // local.set, local.tee
		if _, err := c.pop(t); err != nil {
			return err
		}
	}
	if in.Op != 0x21 { // local.get, local.tee
		c.push(t)
	}
	return nil
}

// memoryOps gives the value type and the base-2 logarithm of the width of opcodes 0x28 to 0x3E.
var memoryOps = [...]struct {
	typ   ValType
	align uint32
}{
	{ValTypeI32, 2}, {ValTypeI64, 3}, {ValTypeF32, 2}, {ValTypeF64, 3}, // load
	{ValTypeI32, 0}, {ValTypeI32, 0}, {ValTypeI32, 1}, {ValTypeI32, 1}, // i32.load8, load16
	{ValTypeI64, 0}, {ValTypeI64, 0}, {ValTypeI64, 1}, {ValTypeI64, 1}, // i64.load8, load16
	{ValTypeI64, 2}, {ValTypeI64, 2}, // i64.load32
	{ValTypeI32, 2}, {ValTypeI64, 3}, {ValTypeF32, 2}, {ValTypeF64, 3}, // store
	{ValTypeI32, 0}, {ValTypeI32, 1}, // i32.store8, store16
	{ValTypeI64, 0}, {ValTypeI64, 1}, {ValTypeI64, 2}, // i64.store8, store16, store32
}

func (c *checker) memory(in *Instr) error {
	if c.spaces.memories == 0 {
		return invalid("unknown memory 0")
	}
	switch in.Op {
	case 0x3F: // memory.size
		c.push(ValTypeI32)
		return nil
	case 0x40: // memory.grow
		return c.apply([]ValType{ValTypeI32}, []ValType{ValTypeI32})
	}
	op := memoryOps[in.Op-0x28]
	if in.Align > op.align {
		return invalid("alignment must not be larger than natural")
	}
	if in.Op >= 0x36 { // stores
		return c.apply([]ValType{ValTypeI32, op.typ}, nil)
	}
	return c.apply([]ValType{ValTypeI32}, []ValType{op.typ})
}

// conversions gives the operand and result types of opcodes 0xA7 to 0xBF.
var conversions = [...][2]ValType{
	{ValTypeI64, ValTypeI32},                                                                               // i32.wrap_i64
	{ValTypeF32, ValTypeI32}, {ValTypeF32, ValTypeI32}, {ValTypeF64, ValTypeI32}, {ValTypeF64, ValTypeI32}, // i32.trunc
	{ValTypeI32, ValTypeI64}, {ValTypeI32, ValTypeI64}, // i64.extend
	{ValTypeF32, ValTypeI64}, {ValTypeF32, ValTypeI64}, {ValTypeF64, ValTypeI64}, {ValTypeF64, ValTypeI64}, // i64.trunc
	{ValTypeI32, ValTypeF32}, {ValTypeI32, ValTypeF32}, {ValTypeI64, ValTypeF32}, {ValTypeI64, ValTypeF32}, // f32.convert
	{ValTypeF64, ValTypeF32},                                                                               // f32.demote
	{ValTypeI32, ValTypeF64}, {ValTypeI32, ValTypeF64}, {ValTypeI64, ValTypeF64}, {ValTypeI64, ValTypeF64}, // f64.convert
	{ValTypeF32, ValTypeF64},                           // f64.promote
	{ValTypeF32, ValTypeI32}, {ValTypeF64, ValTypeI64}, // reinterpret to integer
	{ValTypeI32, ValTypeF32}, {ValTypeI64, ValTypeF64}, // reinterpret to float
}

// numericRanges gives the type of each run of consecutive numeric opcodes, by its last opcode.
var numericRanges = [...]struct {
	last     byte
	operands int
	operand  ValType
	result   ValType
}{
	{0x45, 1, ValTypeI32, ValTypeI32}, {0x4F, 2, ValTypeI32, ValTypeI32}, // i32 tests
	{0x50, 1, ValTypeI64, ValTypeI32}, {0x5A, 2, ValTypeI64, ValTypeI32}, // i64 tests
	{0x60, 2, ValTypeF32, ValTypeI32}, {0x66, 2, ValTypeF64, ValTypeI32}, // float comparisons
	{0x69, 1, ValTypeI32, ValTypeI32}, {0x78, 2, ValTypeI32, ValTypeI32},
	{0x7B, 1, ValTypeI64, ValTypeI64}, {0x8A, 2, ValTypeI64, ValTypeI64},
	{0x91, 1, ValTypeF32, ValTypeF32}, {0x98, 2, ValTypeF32, ValTypeF32},
	{0x9F, 1, ValTypeF64, ValTypeF64}, {0xA6, 2, ValTypeF64, ValTypeF64},
}

func numericType(op byte) (params, results []ValType, ok bool) {
	switch {
	case op == 0x41 || op == 0x42 || op == 0x43 || op == 0x44: // constants: 0x7F down to 0x7C
		return nil, []ValType{ValTypeI32 - ValType(op-0x41)}, true
	case op >= 0xA7 && op <= 0xBF:
		conv := conversions[op-0xA7]
		return conv[:1], conv[1:], true
	case op < 0x45 || op > 0xA6:
		return nil, nil, false
	}
	for _, r := range numericRanges {
		if op <= r.last {
			return []ValType{r.operand, r.operand}[:r.operands], []ValType{r.result}, true
		}
	}
	return nil, nil, false
}
