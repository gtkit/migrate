// Package migrationcheck 在应用构建前检查迁移源码。
package migrationcheck

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/gtkit/migrate/v2/internal/regularfile"
)

const schemaObject = `(?:database|schema|table|view|index|trigger|function|procedure|event|sequence|type|user|role|server|tablespace)`

var (
	sqlComments  = regexp.MustCompile(`(?s)/\*![0-9]*\s*(.*?)\*/|/\*.*?\*/|--[^\n]*|#[^\n]*`)
	sqlStatement = regexp.MustCompile(`(?is)^(?:` +
		`create(?:\s+(?:or\s+replace|temporary|temp|unique|fulltext|spatial|materialized))*\s+` + schemaObject + `\b|` +
		`(?:alter|drop|rename)\s+(?:temporary\s+|materialized\s+)?` + schemaObject + `\b|` +
		`(?:lock|unlock)\s+tables\b|truncate\s+\S|select\s+\S|` +
		`(?:insert|replace)\s+(?:ignore\s+)?into\b|delete\s+from\b|update\s+\S+\s+set\b|` +
		`with\s+(?:recursive\s+)?\w+\s+as\s*\()`)
)

// CheckDir 检查迁移目录和子目录，返回首个违规位置或文件访问错误。
func CheckDir(directory string) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return fmt.Errorf("open migration directory: %w", err)
	}
	walkErr := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if name != "." && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		path := filepath.Join(directory, filepath.FromSlash(name))
		switch strings.ToLower(filepath.Ext(name)) {
		case ".sql":
			return fmt.Errorf("%s:1:1: SQL migration files are forbidden; define the migration with Go structs", path)
		case ".go":
			if strings.HasSuffix(name, "_test.go") {
				return nil
			}
			content, err := regularfile.Read(root, filepath.FromSlash(name))
			if err != nil {
				return fmt.Errorf("read migration %s: %w", path, err)
			}
			return checkFile(path, content)
		default:
			return nil
		}
	})
	return errors.Join(walkErr, root.Close())
}

func checkFile(path string, source []byte) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	var violation error
	for node := range ast.Preorder(file) {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			switch node.Sel.Name {
			case "Exec", "ExecContext", "Raw", "Query", "QueryContext", "QueryRow", "QueryRowContext",
				"Prepare", "PrepareContext", "NamedExec", "NamedExecContext", "Expr", "AutoMigrate":
				violation = fmt.Errorf("%s: %s is forbidden in migrations; use a Go struct and explicit migration methods",
					fset.PositionFor(node.Sel.Pos(), false), node.Sel.Name)
			}
		case ast.Expr:
			var value strings.Builder
			if literalString(node, &value) &&
				sqlStatement.MatchString(strings.TrimSpace(sqlComments.ReplaceAllString(value.String(), " $1 "))) {
				violation = fmt.Errorf("%s: raw SQL is forbidden in migrations; use a Go struct and explicit migration methods",
					fset.PositionFor(node.Pos(), false))
			}
		}
		if violation != nil {
			return violation
		}
	}
	return nil
}

func literalString(expr ast.Expr, value *strings.Builder) bool {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind != token.STRING {
			return false
		}
		part, err := strconv.Unquote(expr.Value)
		if err != nil {
			return false
		}
		value.WriteString(part)
		return true
	case *ast.BinaryExpr:
		return expr.Op == token.ADD && literalString(expr.X, value) && literalString(expr.Y, value)
	case *ast.ParenExpr:
		return literalString(expr.X, value)
	default:
		return false
	}
}
