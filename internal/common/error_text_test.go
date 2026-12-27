package common

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// errorBuilders are the functions that build an error answer, with the number of
// leading arguments that are not shown to the client.
var errorBuilders = map[string]struct{ from, to int }{
	"JSONError":     {3, 5}, // w, status, code, message, details
	"NewAppError":   {1, 2}, // code, message, status, err
	"ErrBadRequest": {0, 1},
	"ErrNotFound":   {0, 1},
	"ErrValidation": {0, 2},
	"newStaffError": {2, 3},
	"fail":          {2, 3},
}

// errorTypes are the types whose message and details fields are shown to the
// client.
var errorTypes = map[string]bool{
	"AppError": true, "apiError": true, "staffError": true, "validationError": true,
	"discountError": true, "webhookError": true, "csvUploadError": true, "endpointError": true,
}

var errorName = regexp.MustCompile(`^(err|.*Err)$`)

// TestErrorAnswersHoldNoErrorText reads the source of every package and fails when
// an answer is built from the text of an error, which can hold driver messages,
// addresses or file names. Answer with common.WriteError, or give the error a
// message written for the client (common.ErrBadRequest and friends).
func TestErrorAnswersHoldNoErrorText(t *testing.T) {
	files := token.NewFileSet()
	checked := 0
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(files, path, nil, 0)
			if err != nil {
				return err
			}
			checked++
			for _, problem := range errorTextProblems(files, file) {
				t.Error(problem)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 100 {
		t.Fatalf("only %d files were checked", checked)
	}
}

func TestErrorTextProblems(t *testing.T) {
	for name, tc := range map[string]struct {
		code string
		want bool
	}{
		"message":              {`common.JSONError(w, 500, "INTERNAL", err.Error(), nil)`, true},
		"part of the message":  {`common.JSONError(w, 500, "INTERNAL", "failed: "+err.Error(), nil)`, true},
		"formatted":            {`common.JSONError(w, 500, "INTERNAL", fmt.Sprintf("failed: %v", err), nil)`, true},
		"details":              {`common.JSONError(w, 400, "INVALID", "invalid", err.Error())`, true},
		"nested details":       {`common.JSONError(w, 400, "INVALID", "invalid", map[string]any{"reason": loadErr.Error()})`, true},
		"app error":            {`return common.NewAppError("INTERNAL", err.Error(), 500, nil)`, true},
		"app error literal":    {`return &common.AppError{Message: err.Error()}`, true},
		"plain text":           {`http.Error(w, "nope", 500)`, true},
		"wrapped cause":        {`return common.NewAppError("CONFLICT", "slug is taken", 409, err)`, false},
		"cause of a literal":   {`return &common.AppError{Message: "slug is taken", Err: err}`, false},
		"mapped by a function": {`common.JSONError(w, 502, "REFUND_FAILED", refundFailureMessage(err), nil)`, false},
		"logged":               {`log.Warn().Str("reason", err.Error()).Msg("x")`, false},
	} {
		t.Run(name, func(t *testing.T) {
			files := token.NewFileSet()
			file, err := parser.ParseFile(files, "x.go", "package x\nfunc f() {\n"+tc.code+"\n}", 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := errorTextProblems(files, file); (len(got) > 0) != tc.want {
				t.Errorf("problems = %v, want any: %v", got, tc.want)
			}
		})
	}
}

func errorTextProblems(files *token.FileSet, file *ast.File) []string {
	var problems []string
	report := func(at ast.Node, what string) {
		problems = append(problems, fmt.Sprintf("%s: %s", files.Position(at.Pos()), what))
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" && isIdent(sel.X, "http") {
				report(n, "http.Error answers with plain text; use common.JSONError")
			}
			shown, ok := errorBuilders[name(n.Fun)]
			if !ok || len(n.Args) < shown.to {
				return true
			}
			for _, arg := range n.Args[shown.from:shown.to] {
				if holdsErrorText(arg) {
					report(arg, "the client would see the text of an error")
				}
			}
		case *ast.CompositeLit:
			if !errorTypes[name(n.Type)] {
				return true
			}
			for _, element := range n.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch strings.ToLower(name(field.Key)) {
				case "message", "details", "reason":
					if holdsErrorText(field.Value) {
						report(field, "the client would see the text of an error")
					}
				}
			}
		}
		return true
	})
	return problems
}

// holdsErrorText reports whether the value of e contains the text of an error:
// err.Error(), err itself, or err formatted by fmt. A function that is given the
// error (refundFailureMessage(err)) is trusted to choose its own words.
func holdsErrorText(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			switch {
			case ok && sel.Sel.Name == "Error" && len(n.Args) == 0:
				found = true
			case ok && isIdent(sel.X, "fmt"), name(n.Fun) == "string":
				return true
			}
			return false
		case *ast.SelectorExpr:
			return false // a field, such as appErr.Message, is written for the client
		case *ast.Ident:
			found = found || errorName.MatchString(n.Name)
		}
		return true
	})
	return found
}

func isIdent(e ast.Expr, want string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == want
}

// name is the last part of a possibly qualified name.
func name(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.StarExpr:
		return name(e.X)
	}
	return ""
}
