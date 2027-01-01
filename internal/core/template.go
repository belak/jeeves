package core

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nikolalohinski/gonja/v2/builtins"
	statements "github.com/nikolalohinski/gonja/v2/builtins/control_structures"
	"github.com/nikolalohinski/gonja/v2/config"
	"github.com/nikolalohinski/gonja/v2/exec"
	"github.com/nikolalohinski/gonja/v2/loaders"
	"github.com/nikolalohinski/gonja/v2/nodes"
	"github.com/nikolalohinski/gonja/v2/parser"
	"github.com/nikolalohinski/gonja/v2/tokens"
)

// template is a name template that has been checked against a schema.
type template struct{ compiled *exec.Template }

// compile parses a template, which can only use if blocks, the pad and join
// filters, and fields that exist. A folder's can only use item fields.
func compile(source string, schema *Schema, folder bool) (*template, error) {
	ifBlock, _ := builtins.ControlStructures.Get("if")
	in, _ := builtins.Tests.Get("in")
	environment := &exec.Environment{
		Context: exec.EmptyContext(),
		Methods: builtins.Methods,
		Tests:   exec.NewTestSet(map[string]exec.TestFunction{"in": in}),
		Filters: exec.NewFilterSet(map[string]exec.FilterFunction{
			"pad": pad, "join": join,
		}),
		ControlStructures: exec.NewControlStructureSet(
			map[string]parser.ControlStructureParser{"if": ifBlock}),
	}
	cfg := config.New()
	cfg.StrictUndefined = true
	loader, err := loaders.NewShiftedLoader("name",
		bytes.NewReader([]byte(source)),
		loaders.MustNewMemoryLoader(map[string]string{}))
	if err != nil {
		return nil, err
	}
	compiled, err := exec.NewTemplate("name", cfg, loader, environment)
	if err != nil {
		return nil, err
	}

	var c checker
	c.nodes(compiled.Root().Nodes)
	slices.Sort(c.fields)
	for _, name := range c.fields {
		def := schema.Field(name)
		// Source fields aren't in files, measured ones come too late, and
		// IDs are never a name.
		if def == nil || def.Role == RoleSource ||
			def.Role == RoleMeasured || def.Role == RoleID {
			return nil, fmt.Errorf("unknown field: %s", name)
		}
		if folder && def.Scope != ScopeItem {
			return nil, fmt.Errorf(
				"%s can differ by file, so it can't name a folder", name)
		}
	}
	if c.problem != nil {
		return nil, c.problem
	}
	return &template{compiled}, nil
}

// checker walks a parsed template. It goes into what isn't allowed too, so
// that every unknown field is found.
type checker struct {
	fields  []string
	problem error // the first thing that isn't allowed
}

func (c *checker) refuse(what string) {
	if c.problem == nil {
		c.problem = errors.New("can't use " + what)
	}
}

func (c *checker) nodes(list []nodes.Node) {
	for _, node := range list {
		switch n := node.(type) {
		case nil, *nodes.Data, *nodes.Comment:
		case *nodes.Output:
			if n.Condition != nil {
				c.refuse("`if` inside {{ }}")
			}
			c.expression(n.Expression)
			c.optional(n.Condition, n.Alternative)
		case *nodes.ControlStructureBlock:
			block, ok := n.ControlStructure.(*statements.IfControlStructure)
			if !ok {
				c.refuse("the " + n.Name + " block")
				continue
			}
			// gonja takes branches after `else`, and picks the wrong one.
			// Each wrapper is named after the tag that ends it.
			for i, wrapper := range block.Wrappers {
				if wrapper.EndTag != "endif" && i > 0 &&
					block.Wrappers[i-1].EndTag == "else" {
					c.refuse("`elif` or `else` after `else`")
				}
			}
			c.expressions(block.Conditions)
			for _, wrapper := range block.Wrappers {
				c.nodes(wrapper.Nodes)
			}
		default:
			c.refuse("this syntax")
		}
	}
}

// operators are the binary ones that work with a missing field.
var operators = []tokens.Type{
	tokens.And, tokens.Or, tokens.Equals, tokens.Ne, tokens.Tilde,
	tokens.LowerThan, tokens.LowerThanOrEqual,
	tokens.GreaterThan, tokens.GreaterThanOrEqual,
}

// expression checks one expression. Anything not listed here is refused.
func (c *checker) expression(node nodes.Node) {
	switch n := node.(type) {
	case *nodes.Name:
		c.fields = append(c.fields, n.Name.Val)
	case *nodes.String, *nodes.Integer, *nodes.Bool, *nodes.None:
	case *nodes.List:
		c.expressions(n.Val)
	case *nodes.Tuple:
		c.expressions(n.Val)
	case *nodes.Negation:
		c.expression(n.Term)
	case *nodes.BinaryExpression:
		if !slices.Contains(operators, n.Operator.Token.Type) {
			c.refuse("`" + n.Operator.Token.Val + "`")
		}
		c.expression(n.Left)
		c.expression(n.Right)
	case *nodes.TestExpression:
		if n.Test.Name != "in" {
			c.refuse("the test " + n.Test.Name)
		} else if len(n.Test.Args) != 1 || len(n.Test.Kwargs) != 0 {
			c.refuse("`in` like this")
		}
		c.expression(n.Expression)
		c.arguments(n.Test.Args, n.Test.Kwargs)
	case *nodes.FilteredExpression:
		c.expression(n.Expression)
		for _, filter := range n.Filters {
			c.filter(filter)
		}
	case *nodes.ConditionalExpression:
		c.refuse("`if` in an expression")
		c.expression(n.Expression)
		c.expression(n.Condition)
		c.optional(n.Alternative)
	case *nodes.UnaryExpression:
		c.refuse("a sign")
		c.expression(n.Term)
	case *nodes.GetAttribute:
		c.refuse("an attribute")
		c.expression(n.Node)
	case *nodes.GetItem:
		c.refuse("a subscript")
		c.expression(n.Node)
		c.optional(n.Arg)
	case *nodes.GetSlice:
		c.refuse("a slice")
		c.expression(n.Node)
		c.optional(n.Start, n.End, n.Step)
	case *nodes.Call:
		c.refuse("a function call")
		c.expression(n.Func)
		c.arguments(n.Args, n.Kwargs)
	default:
		c.refuse("this expression")
	}
}

// optional checks the expressions that are there.
func (c *checker) optional(list ...nodes.Node) {
	for _, node := range list {
		if node != nil {
			c.expression(node)
		}
	}
}

func (c *checker) expressions(list []nodes.Expression) {
	for _, e := range list {
		c.expression(e)
	}
}

func (c *checker) arguments(
	args []nodes.Expression, kwargs map[string]nodes.Expression,
) {
	c.expressions(args)
	for _, name := range slices.Sorted(maps.Keys(kwargs)) {
		c.expression(kwargs[name])
	}
}

func (c *checker) filter(filter *nodes.FilterCall) {
	plain := len(filter.Kwargs) == 0
	switch filter.Name {
	case "pad":
		width := false
		if plain && len(filter.Args) == 1 {
			_, width = filter.Args[0].(*nodes.Integer)
		}
		if !width {
			c.refuse("pad without a width such as pad(2)")
		}
	case "join":
		if !plain || len(filter.Args) > 1 {
			c.refuse("join with more than a separator")
		}
	default:
		c.refuse("unknown filter: " + filter.Name)
	}
	c.arguments(filter.Args, filter.Kwargs)
}

// pad adds leading zeros to reach a width. A missing value stays empty.
func pad(_ *exec.Evaluator, in *exec.Value, args *exec.VarArgs) *exec.Value {
	s := in.String()
	if s != "" {
		s = strings.Repeat("0", max(0, args.First().Integer()-len(s))) + s
	}
	return exec.AsValue(s)
}

// join joins a list. Other values are left alone.
func join(_ *exec.Evaluator, in *exec.Value, args *exec.VarArgs) *exec.Value {
	if !in.IsList() {
		return in
	}
	separator := ""
	if len(args.Args) > 0 {
		separator = args.First().String()
	}
	var parts []string
	in.Iterate(func(_, _ int, item, _ *exec.Value) bool {
		parts = append(parts, item.String())
		return true
	}, func() {})
	return exec.AsValue(strings.Join(parts, separator))
}

// render runs the template on these fields, where overrides win. A field
// without a value is empty.
func (t *template) render(
	schema *Schema, fields, overrides Fields,
) (string, error) {
	context := map[string]any{}
	for _, def := range schema.Fields {
		// Templates can't use these, and some aren't text.
		if def.Role == RoleMeasured {
			continue
		}
		value, ok := overrides[def.Name]
		if !ok {
			value = fields[def.Name]
		}
		context[def.Name] = templateValue(value)
	}
	return t.compiled.ExecuteToString(exec.NewContext(context))
}

func templateValue(value Value) any {
	if isEmpty(value) {
		return ""
	}
	switch v := value.(type) {
	case Int:
		return int(v)
	case Bool:
		return bool(v)
	case List:
		return []string(v)
	case Text:
		return string(v)
	}
	panic(fmt.Sprintf("unknown value: %T", value))
}
