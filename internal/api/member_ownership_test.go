package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The scan targets member syntax. The inventory still has to distinguish local formats
// from responses and follow keys passed through arbitrary variables.
func TestAgentJSONMemberOwnership(t *testing.T) {
	fset := token.NewFileSet()
	parse := func(dir string) []*ast.File {
		t.Helper()
		paths, err := filepath.Glob(filepath.Join("..", dir, "*.go"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("find sources in %s: %v", dir, err)
		}
		var files []*ast.File
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") || (dir == "agent" && filepath.Base(path) != "routes.go" && filepath.Base(path) != "approvals.go") {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
		}
		return files
	}
	owned := map[string]bool{}
	for _, dir := range []string{"api", "logs", "metrics", "session"} {
		for _, file := range parse(dir) {
			ast.Inspect(file, func(n ast.Node) bool {
				if field, ok := n.(*ast.Field); ok && field.Tag != nil {
					owned[strings.ToLower(jsonTagName(field.Tag))] = true
				}
				return true
			})
		}
	}

	// These keys belong to local formats. Scope exceptions to the file and use.
	allowed := map[string]string{
		"cli/backups.go:map key:backup":     "backup query parameter",
		"cli/checkout.go:argument:modified": "checkout metadata",
		"cli/context.go:tag:environment":    "CLI context output",
		"cli/context.go:tag:project":        "CLI context output",
		"cli/deploy.go:map key:destroy":     "CLI flag table",
		"cli/deploy.go:map key:diagnostics": "CLI flag table",
		"cli/deploy.go:map key:exec":        "CLI flag table",
		"cli/deploy.go:map key:remove":      "CLI flag table",
		"cli/deploy.go:map key:restore":     "CLI flag table",
		"cli/deployall.go:map key:apps":     "CLI batch output",
		"cli/operation_events.go:switch:id": "SSE framing field",
		"cli/setup.go:tag:dry_run":          "CLI setup output",
		"cli/setup.go:tag:environment":      "CLI setup output",
		"cli/setup.go:tag:ok":               "CLI setup output",
		"cli/setup.go:tag:project":          "CLI setup output",
		"cli/setup.go:tag:remove":           "CLI setup output",
		"cli/setup.go:tag:steps":            "CLI setup output",
		"cli/setup.go:tag:target":           "CLI setup output",
		"cli/setup.go:tag:token":            "CLI setup output",
		"cli/version.go:tag:version":        "CLI version output",
		"mcp/server.go:index:command":       "MCP input schema",
		"mcp/server.go:list:role":           "MCP tool input",
		"mcp/server.go:list:version":        "MCP tool input",
		"mcp/server.go:map key:approval_id": "MCP tool input or output",
		"mcp/server.go:map key:backup":      "backup query parameter",
		"mcp/server.go:map key:dry_run":     "MCP tool input or output",
		"mcp/server.go:map key:expires":     "MCP tool input or output",
		"mcp/server.go:map key:plan":        "MCP tool input or output",
		"mcp/server.go:map key:result":      "MCP tool input or output",
		"mcp/server.go:map key:role":        "MCP tool input or output",
		"mcp/server.go:map key:status":      "MCP tool input or output",
		"mcp/server.go:map key:version":     "MCP tool input or output",
		"mcp/server.go:tag:backup_run_id":   "MCP tool input or output",
		"mcp/server.go:tag:checks":          "MCP tool input or output",
		"mcp/server.go:tag:command":         "MCP tool input or output",
		"mcp/server.go:tag:dry_run":         "MCP tool input or output",
		"mcp/server.go:tag:key":             "MCP tool input or output",
		"mcp/server.go:tag:operation_id":    "MCP tool input or output",
		"mcp/server.go:tag:reason":          "MCP tool input or output",
		"mcp/server.go:tag:role":            "MCP tool input or output",
		"mcp/server.go:tag:since":           "MCP tool input or output",
		"mcp/server.go:tag:state":           "MCP tool input or output",
		"mcp/server.go:tag:timeout":         "MCP tool input or output",
		"mcp/server.go:tag:version":         "MCP tool input or output",
		"setup/facts.go:switch:docker":      "SSH fact protocol",
		"setup/steps.go:map key:start":      "setup action verb",
		"setup/steps.go:tag:detail":         "setup progress output",
		"setup/steps.go:tag:status":         "setup progress output",
		"setup/steps.go:tag:step":           "setup progress output",
		"tui/model.go:index:apps":           "TUI polling task name",
		"cli/agent_error.go:tag:code":       "CLI connection error",
		"cli/agent_error.go:tag:reason":     "CLI connection error",
		"cli/checkout.go:index:modified":    "checkout metadata",
		"cli/checkout.go:index:commit":      "checkout metadata",
		"cli/deploy.go:index:checks":        "CLI operation summary",
		"cli/deployall.go:tag:app":          "CLI batch summary",
		"cli/deployall.go:tag:state":        "CLI batch summary",
		"cli/deployall.go:tag:result":       "CLI batch summary",
		"cli/secretset.go:tag:key":          "local secret guide template",
		"cli/secretset.go:tag:type":         "local secret guide template",
		"cli/secretimport.go:tag:secrets":   "CLI import summary",
		"cli/secretimport.go:tag:missing":   "CLI import summary",
	}
	report := func(n ast.Expr, use, name string) {
		if name == "" || name == "-" || !owned[strings.ToLower(name)] {
			return
		}
		pos := fset.Position(n.Pos())
		path := strings.TrimPrefix(filepath.ToSlash(pos.Filename), "../")
		if _, ok := allowed[path+":"+use+":"+name]; !ok {
			t.Errorf("%s:%d: %s %q must use the shared API declaration", path, pos.Line, use, name)
		}
	}

	// The text log row is a second view of the same agent contract.
	for _, file := range parse("api") {
		ast.Inspect(file, func(n ast.Node) bool {
			if typ, ok := n.(*ast.TypeSpec); ok && typ.Name.Name == "LogRecordText" {
				if row, ok := typ.Type.(*ast.StructType); ok {
					for _, field := range row.Fields.List {
						if field.Tag != nil {
							report(field.Tag, "tag", jsonTagName(field.Tag))
						}
					}
				}
			}
			return true
		})
	}
	for _, dir := range []string{"cli", "mcp", "tui", "agentclient", "setup", "agent"} {
		for _, file := range parse(dir) {
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Field:
					if n.Tag != nil {
						report(n.Tag, "tag", jsonTagName(n.Tag))
					}
				case *ast.IndexExpr:
					report(n.Index, "index", stringLiteral(n.Index))
				case *ast.KeyValueExpr:
					report(n.Key, "map key", stringLiteral(n.Key))
				case *ast.BinaryExpr:
					if n.Op == token.EQL || n.Op == token.NEQ {
						if isMemberKey(n.X) {
							report(n.Y, "comparison", stringLiteral(n.Y))
						}
						if isMemberKey(n.Y) {
							report(n.X, "comparison", stringLiteral(n.X))
						}
					}
				case *ast.SwitchStmt:
					if isMemberKey(n.Tag) {
						for _, stmt := range n.Body.List {
							for _, expr := range stmt.(*ast.CaseClause).List {
								report(expr, "switch", stringLiteral(expr))
							}
						}
					}
				case *ast.CallExpr:
					if len(n.Args) == 0 {
						break
					}
					switch callName(n.Fun) {
					case "delete", "exactFields", "exactOnlyFields", "SplitJSONMembers":
						for _, arg := range n.Args[1:] {
							report(arg, "argument", stringLiteral(arg))
							if list, ok := arg.(*ast.CompositeLit); ok {
								for _, expr := range list.Elts {
									report(expr, "argument", stringLiteral(expr))
								}
							}
						}
					case "legacyString":
						report(n.Args[0], "argument", stringLiteral(n.Args[0]))
					case "EqualFold":
						if len(n.Args) == 2 && isMemberKey(n.Args[0]) {
							report(n.Args[1], "comparison", stringLiteral(n.Args[1]))
						}
					}
				case *ast.RangeStmt:
					if list, ok := n.X.(*ast.CompositeLit); ok {
						for _, expr := range list.Elts {
							report(expr, "list", stringLiteral(expr))
						}
					}
				case *ast.AssignStmt:
					if len(n.Lhs) == 1 && len(n.Rhs) == 1 && callName(n.Lhs[0]) == "order" {
						if list, ok := n.Rhs[0].(*ast.CompositeLit); ok {
							for _, expr := range list.Elts {
								report(expr, "list", stringLiteral(expr))
							}
						}
					}
				}
				return true
			})
		}
	}
}

func callName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func isMemberKey(e ast.Expr) bool {
	if c, ok := e.(*ast.CallExpr); ok && callName(c.Fun) == "ToLower" && len(c.Args) == 1 {
		e = c.Args[0]
	}
	switch callName(e) {
	case "k", "key", "field", "folded":
		return true
	}
	return false
}

func stringLiteral(e ast.Expr) string {
	if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		value, _ := strconv.Unquote(lit.Value)
		return value
	}
	return ""
}

func jsonTagName(tag *ast.BasicLit) string {
	name, _, _ := strings.Cut(reflect.StructTag(stringLiteral(tag)).Get("json"), ",")
	return name
}
