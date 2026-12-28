package cmd

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func renderProjectTemplateSource(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("bean/internal/project/" + name + ".go.tpl")
	require.NoError(t, err)
	tmpl, err := template.New(name).Option("missingkey=error").Parse(string(data))
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, tmpl.Execute(&buf, Project{PkgPath: "example.com/app", PkgName: "app", Copyright: "// Test project"}))
	return buf.Bytes()
}

// AST checks render source templates without resolving generated-project dependencies.
func renderProjectTemplate(t *testing.T, name string) *ast.File {
	t.Helper()
	source := renderProjectTemplateSource(t, name)
	file, err := parser.ParseFile(token.NewFileSet(), name+".go", source, parser.AllErrors)
	require.NoError(t, err, string(source))
	return file
}

func templateNode(t *testing.T, node ast.Node) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, format.Node(&buf, token.NewFileSet(), node))
	return buf.String()
}

func templateFunc(t *testing.T, file *ast.File, name string) *ast.FuncDecl {
	t.Helper()
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn
		}
	}
	t.Fatalf("function %s not found", name)
	return nil
}

func templateCalls(t *testing.T, node ast.Node, name string) []*ast.CallExpr {
	t.Helper()
	var calls []*ast.CallExpr
	ast.Inspect(node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && templateNode(t, call.Fun) == name {
			calls = append(calls, call)
		}
		return true
	})
	return calls
}

func assertTemplateErrorGuard(t *testing.T, node ast.Node, callName, message string) {
	t.Helper()
	var found bool
	ast.Inspect(node, func(n ast.Node) bool {
		guard, ok := n.(*ast.IfStmt)
		if !ok || guard.Init == nil || len(templateCalls(t, guard.Init, callName)) == 0 {
			return true
		}
		found = true
		assert.Equal(t, "err != nil", templateNode(t, guard.Cond))
		require.Len(t, guard.Body.List, 1)
		assert.Equal(t, "return fmt.Errorf("+message+", err)", templateNode(t, guard.Body.List[0]))
		return true
	})
	assert.True(t, found, "missing error guard for %s", callName)
}

func TestProjectRedisModuleTemplate(t *testing.T) {
	data, err := os.ReadFile("bean/internal/project/go.mod.tpl")
	require.NoError(t, err)
	tmpl, err := template.New("go.mod").Option("missingkey=error").Parse(string(data))
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, tmpl.Execute(&buf, Project{PkgPath: "example.com/app"}))
	assert.Contains(t, buf.String(), "github.com/redis/go-redis/v9 v9.24.0")
	assert.NotContains(t, buf.String(), "github.com/go-redis/redis/v8")
	for line := range strings.SplitSeq(buf.String(), "\n") {
		assert.False(t, strings.HasPrefix(strings.TrimSpace(line), "replace "), "template must not retain local verification replacements")
	}
}

func TestProjectCommandTemplateSyntax(t *testing.T) {
	for _, name := range []string{"commands/route", "commands/gopher/gopher", "commands/gopher/helloworld", "commands/root", "commands/start", "routers/route"} {
		t.Run(name, func(t *testing.T) { renderProjectTemplate(t, name) })
	}
}

func TestProjectRouteTemplate(t *testing.T) {
	file := renderProjectTemplate(t, "commands/route")
	var runE bool
	ast.Inspect(file, func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok && templateNode(t, kv.Value) == "routeList" {
			assert.Equal(t, "RunE", templateNode(t, kv.Key))
			runE = true
		}
		return true
	})
	require.True(t, runE, "route list must propagate errors through Cobra")
	fn := templateFunc(t, file, "routeList")
	require.NotNil(t, fn.Type.Results)
	assert.Equal(t, "error", templateNode(t, fn.Type.Results.List[0].Type))
	require.Len(t, templateCalls(t, fn, "bean.New"), 1)
	assert.Contains(t, templateNode(t, fn.Body), `return fmt.Errorf("initialize bean: %w", err)`)
	assertTemplateErrorGuard(t, fn, "routers.Init", `"initialize routes: %w"`)
	assertTemplateErrorGuard(t, fn, "table.Append", `"append route row: %w"`)

	header := templateCalls(t, fn, "table.Header")
	require.Len(t, header, 1)
	var headings []string
	for _, arg := range header[0].Args {
		headings = append(headings, templateNode(t, arg))
	}
	assert.Equal(t, []string{`"Path"`, `"Method"`, `"Handler"`}, headings)
	assert.Empty(t, templateCalls(t, fn, "table.SetHeader"))

	var jsonBranch *ast.IfStmt
	var tableBranch *ast.IfStmt
	ast.Inspect(fn, func(n ast.Node) bool {
		if stmt, ok := n.(*ast.IfStmt); ok {
			switch templateNode(t, stmt.Cond) {
			case "isJsonOutput":
				jsonBranch = stmt
			case "!isJsonOutput":
				tableBranch = stmt
			}
		}
		return true
	})
	require.NotNil(t, tableBranch)
	assert.Len(t, templateCalls(t, tableBranch, "table.Append"), 1, "JSON must not append table rows")
	require.NotNil(t, jsonBranch)
	require.Len(t, jsonBranch.Body.List, 1)
	assert.Equal(t, "return json.NewEncoder(os.Stdout).Encode(jsonOutput)", templateNode(t, jsonBranch.Body.List[0]))
	assert.Equal(t, "return table.Render()", templateNode(t, fn.Body.List[len(fn.Body.List)-1]))
	assert.Empty(t, templateCalls(t, fn, "log.Fatalf"))
	assert.Empty(t, templateCalls(t, fn, "sort.SearchStrings"), "registered routes are already filtered by the router")
}

// Compile and execute the rendered command against the local framework and template dependencies.
func TestProjectRouteTemplateRuntime(t *testing.T) {
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	dir := t.TempDir()
	write := func(name string, content []byte) {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, content, 0o600))
	}
	modSource, err := os.ReadFile("bean/internal/project/go.mod.tpl")
	require.NoError(t, err)
	tmpl, err := template.New("go.mod").Parse(string(modSource))
	require.NoError(t, err)
	var mod bytes.Buffer
	require.NoError(t, tmpl.Execute(&mod, Project{PkgPath: "example.com/app"}))
	fmt.Fprintf(&mod, "\nreplace github.com/retail-ai-inc/bean/v3 => %q\n", root)
	write("go.mod", mod.Bytes())
	sums, err := os.ReadFile(filepath.Join(root, "go.sum"))
	require.NoError(t, err)
	write("go.sum", sums)
	write("commands/route.go", renderProjectTemplateSource(t, "commands/route"))
	write("routers/route.go", []byte(`package routers

import (
    "net/http"
    "github.com/labstack/echo/v5"
    "github.com/retail-ai-inc/bean/v3"
)

func items(c *echo.Context) error { return c.NoContent(http.StatusOK) }
func Init(b *bean.Bean, _ bool) error {
    b.Echo.GET("/items", items)
    b.Echo.POST("/items", items)
    return nil
}
`))
	write("commands/route_test.go", []byte(`package commands

import (
    "encoding/json"
    "io"
    "os"
    "sort"
    "strings"
    "testing"
    "github.com/retail-ai-inc/bean/v3/config"
    "github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{Use: "test"}

func TestRouteList(t *testing.T) {
    cases := []struct {
        name string
        methods []string
    }{
        {"empty", nil},
        {"unsorted", []string{"POST", "GET"}},
        {"lowercase", []string{"post", "get"}},
        {"whitespace", []string{" POST ", " get "}},
    }
    for _, tt := range cases {
        for _, asJSON := range []bool{true, false} {
            mode := "table"
            if asJSON { mode = "json" }
            t.Run(tt.name+"/"+mode, func(t *testing.T) {
                originalConfig := config.Bean
                defer func() { config.Bean = originalConfig }()
                config.Bean = &config.Config{}
                config.Bean.HTTP.AllowedMethod = tt.methods
                isJsonOutput = asJSON
                out, err := os.CreateTemp(t.TempDir(), "routes")
                if err != nil { t.Fatal(err) }
                originalStdout := os.Stdout
                os.Stdout = out
                defer func() { os.Stdout = originalStdout; out.Close() }()
                if err := routeList(&cobra.Command{}, nil); err != nil { t.Fatal(err) }
                if _, err := out.Seek(0, io.SeekStart); err != nil { t.Fatal(err) }
                if asJSON {
                    var routes []struct { Path, Method string }
                    if err := json.NewDecoder(out).Decode(&routes); err != nil { t.Fatal(err) }
                    if len(routes) != 2 { t.Fatalf("expected two routes, got %v", routes) }
                    methods := make([]string, 0, len(routes))
                    for _, route := range routes {
                        if route.Path != "/items" { t.Fatalf("unexpected path: %v", route) }
                        methods = append(methods, route.Method)
                    }
                    sort.Strings(methods)
                    if strings.Join(methods, ",") != "GET,POST" { t.Fatalf("missing methods: %v", methods) }
                } else {
                    data, err := io.ReadAll(out)
                    if err != nil { t.Fatal(err) }
                    for _, value := range []string{"/items", "GET", "POST"} {
                        if !strings.Contains(string(data), value) { t.Fatalf("missing %s in %s", value, data) }
                    }
                }
            })
        }
    }
}
`))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-mod=mod", "-race", "-count=1", "-timeout=60s", "./commands")
	command.Dir = dir
	command.Env = append(os.Environ(), "GOWORK=off")
	output, err := command.CombinedOutput()
	require.NoError(t, err, string(output))
}

func TestProjectGopherTemplate(t *testing.T) {
	file := renderProjectTemplate(t, "commands/gopher/gopher")
	fn := templateFunc(t, file, "initBean")
	require.Len(t, fn.Type.Results.List, 2)
	assert.Equal(t, "*bean.Bean", templateNode(t, fn.Type.Results.List[0].Type))
	assert.Equal(t, "error", templateNode(t, fn.Type.Results.List[1].Type))
	// The saved error must be package-scoped, not recreated on subsequent calls.
	var saved bool
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
			for _, spec := range gen.Specs {
				v := spec.(*ast.ValueSpec)
				for _, name := range v.Names {
					if name.Name == "initErr" {
						saved = true
						assert.Equal(t, "error", templateNode(t, v.Type))
					}
				}
			}
		}
	}
	require.True(t, saved)
	once := templateCalls(t, fn, "once.Do")
	require.Len(t, once, 1)
	require.Len(t, once[0].Args, 1)
	callback, ok := once[0].Args[0].(*ast.FuncLit)
	require.True(t, ok)
	var savedErrors []string
	ast.Inspect(callback, func(n ast.Node) bool {
		if assignment, ok := n.(*ast.AssignStmt); ok && len(assignment.Lhs) == 1 && templateNode(t, assignment.Lhs[0]) == "initErr" {
			assert.Equal(t, token.ASSIGN, assignment.Tok, "must not shadow saved error")
			savedErrors = append(savedErrors, templateNode(t, assignment.Rhs[0]))
		}
		return true
	})
	assert.Equal(t, []string{`bean.ErrConfigNotLoaded`, `fmt.Errorf("initialize bean: %w", err)`, `fmt.Errorf("initialize databases: %w", err)`}, savedErrors)
	assert.Equal(t, "return b, initErr", templateNode(t, fn.Body.List[len(fn.Body.List)-1]))
	shutdown := templateFunc(t, file, "Shutdown")
	require.Len(t, shutdown.Body.List, 2)
	guard, ok := shutdown.Body.List[0].(*ast.IfStmt)
	require.True(t, ok)
	assert.Equal(t, "b == nil", templateNode(t, guard.Cond))
	assert.Equal(t, "return nil", templateNode(t, guard.Body.List[0]))
	assert.Equal(t, "return b.ShutdownAll()", templateNode(t, shutdown.Body.List[1]))

	hello := renderProjectTemplate(t, "commands/gopher/helloworld")
	constructor := templateFunc(t, hello, "NewHellowWorld")
	assert.Equal(t, "error", templateNode(t, constructor.Type.Results.List[0].Type))
	require.Len(t, constructor.Body.List, 2)
	assert.Equal(t, "_, err := initBean(false)", templateNode(t, constructor.Body.List[0]))
	assert.Equal(t, "return err", templateNode(t, constructor.Body.List[1]))
	var handler *ast.FuncLit
	ast.Inspect(hello, func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok && templateNode(t, kv.Key) == "RunE" {
			handler, _ = kv.Value.(*ast.FuncLit)
		}
		return true
	})
	require.NotNil(t, handler)
	first, ok := handler.Body.List[0].(*ast.IfStmt)
	require.True(t, ok)
	assert.Equal(t, "err := NewHellowWorld()", templateNode(t, first.Init))
	assert.Equal(t, "err != nil", templateNode(t, first.Cond))
	assert.Equal(t, "return err", templateNode(t, first.Body.List[0]))
	assert.Equal(t, "return err", templateNode(t, handler.Body.List[len(handler.Body.List)-1]))
}

func TestProjectRootTemplateShutdownBeforeExit(t *testing.T) {
	fn := templateFunc(t, renderProjectTemplate(t, "commands/root"), "Execute")
	// Require unconditional shutdown immediately after Execute, not a defer
	// (os.Exit skips defers), nor a success-only branch.
	require.Len(t, fn.Body.List, 4)
	assert.Equal(t, "err := rootCmd.Execute()", templateNode(t, fn.Body.List[0]))
	assert.Equal(t, "shutdownErr := gopher.Shutdown()", templateNode(t, fn.Body.List[1]))
	guard, ok := fn.Body.List[3].(*ast.IfStmt)
	require.True(t, ok)
	assert.Equal(t, "err != nil || shutdownErr != nil", templateNode(t, guard.Cond))
	require.Len(t, guard.Body.List, 1)
	assert.Equal(t, "os.Exit(1)", templateNode(t, guard.Body.List[0]))
	assert.Len(t, templateCalls(t, fn, "os.Exit"), 1)
}
