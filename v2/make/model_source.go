package make

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"github.com/gtkit/migrate/v2/internal/regularfile"
	"gorm.io/gorm/schema"
)

// modelPackage 索引当前构建选中的模型源码。生成命令仅读取声明，避免执行业务包的 init。
type modelPackage struct {
	types     map[string]sourceType
	methods   map[string]map[string]*ast.FuncDecl
	constants map[string]ast.Expr
	namer     schema.Namer
}

type sourceType struct {
	spec *ast.TypeSpec
	file *ast.File
	path string
}

func snapshotFromSource(cfg Config, table, snapshotName string) (snapshotSource, bool, error) {
	pkg, err := readModelPackage(cfg)
	if err != nil || pkg == nil {
		return snapshotSource{}, false, err
	}
	var match string
	var unresolved error
	for _, name := range slices.Sorted(maps.Keys(pkg.types)) {
		t := pkg.types[name]
		if _, st := pkg.structDef(name); st == nil || t.spec.Assign.IsValid() {
			continue
		}
		physical, err := pkg.tableName(name)
		if err != nil {
			if unresolved == nil {
				unresolved = fmt.Errorf("%s: %w", t.path, err)
			}
			continue
		}
		if physical == table {
			if match != "" {
				return snapshotSource{}, false, fmt.Errorf("table %q matches both %s and %s in %s", table, match, name, cfg.ModelDir)
			}
			match = name
		}
	}
	if match == "" {
		// 有动态表名时仍可使用已明确命中的模型，但无法断言缺失并生成脚手架。
		if unresolved != nil {
			return snapshotSource{}, false, unresolved
		}
		// 脚手架按约定命名。文件或类型已被占用时，继续生成会留下错误的迁移。
		model := newModel(cfg, table, "")
		if t, ok := pkg.types[model.StructName]; ok {
			return snapshotSource{}, false, fmt.Errorf("%s already declares %s for a different table than %q", t.path, model.StructName, table)
		}
		dest := modelFilePath(cfg, model)
		if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
			if err != nil {
				return snapshotSource{}, false, err
			}
			return snapshotSource{}, false, fmt.Errorf("%s already exists without a model for table %q", dest, table)
		}
		return snapshotSource{}, false, nil
	}
	snapshot, err := pkg.render(match, snapshotName)
	return snapshot, true, err
}

func readModelPackage(cfg Config) (*modelPackage, error) {
	root, err := os.OpenRoot(cfg.ModelDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open model directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, fmt.Errorf("list model directory: %w", err)
	}
	pkg := &modelPackage{
		types: make(map[string]sourceType), methods: make(map[string]map[string]*ast.FuncDecl),
		constants: make(map[string]ast.Expr), namer: modelNamingStrategy(cfg.DB),
	}
	ctx := build.Default
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-tags" {
				ctx.BuildTags = strings.FieldsFunc(setting.Value, func(r rune) bool { return r == ',' || r == ' ' })
			}
		}
	}
	// MatchFile 根据文件名和 build tags 筛选。解析器使用同一次读取的普通文件内容。
	var source []byte
	ctx.OpenFile = func(filename string) (io.ReadCloser, error) {
		data, err := regularfile.Read(root, filepath.Base(filename))
		if err != nil {
			return nil, err
		}
		source = data
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	var packageName string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		active, err := ctx.MatchFile(cfg.ModelDir, name)
		if err != nil {
			return nil, fmt.Errorf("read model file %s: %w", name, err)
		}
		if !active {
			continue
		}
		path := filepath.Join(cfg.ModelDir, name)
		file, err := parser.ParseFile(token.NewFileSet(), path, source, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse model source: %w", err)
		}
		if !ctx.CgoEnabled && slices.ContainsFunc(file.Imports, func(i *ast.ImportSpec) bool { return i.Path.Value == `"C"` }) {
			continue
		}
		if packageName != "" && packageName != file.Name.Name {
			return nil, fmt.Errorf("%s declares package %s, expected %s", path, file.Name, packageName)
		}
		packageName = file.Name.Name
		if err := pkg.index(file, path); err != nil {
			return nil, err
		}
	}
	return pkg, nil
}

func (pkg *modelPackage) index(file *ast.File, path string) error {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					name := s.Name.Name
					if prev, ok := pkg.types[name]; ok {
						return fmt.Errorf("duplicate model type %s in %s and %s", name, prev.path, path)
					}
					pkg.types[name] = sourceType{s, file, path}
				case *ast.ValueSpec:
					if d.Tok == token.CONST && len(s.Names) == len(s.Values) {
						for i, name := range s.Names {
							pkg.constants[name.Name] = s.Values[i]
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil {
				continue
			}
			name := embeddedName(d.Recv.List[0].Type)
			if pkg.methods[name] == nil {
				pkg.methods[name] = make(map[string]*ast.FuncDecl)
			}
			pkg.methods[name][d.Name.Name] = d
		}
	}
	return nil
}

func embeddedName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return embeddedName(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.IndexExpr:
		return embeddedName(t.X)
	case *ast.IndexListExpr:
		return embeddedName(t.X)
	}
	return ""
}

// structDef 同时保留字段声明所在的文件，供派生类型和别名解析导入。
func (pkg *modelPackage) structDef(name string) (sourceType, *ast.StructType) {
	seen := make(map[string]bool)
	for !seen[name] {
		t, ok := pkg.types[name]
		if !ok {
			break
		}
		seen[name] = true
		switch expr := t.spec.Type.(type) {
		case *ast.StructType:
			return t, expr
		case *ast.Ident:
			name = expr.Name
		default:
			return sourceType{}, nil
		}
	}
	return sourceType{}, nil
}

// tableName 支持字符串字面量和本包字符串常量，避免为了取表名而执行业务方法。
func (pkg *modelPackage) tableName(name string) (string, error) {
	method, err := pkg.tableMethod(name)
	if err != nil {
		return "", err
	}
	if method == nil {
		return pkg.namer.TableName(name), nil
	}
	if method.Type.Results.NumFields() != 1 {
		return pkg.namer.TableName(name), nil
	}
	result, ok := method.Type.Results.List[0].Type.(*ast.Ident)
	if ok && result.Name == "string" && method.Type.Params.NumFields() == 0 && method.Body != nil && len(method.Body.List) == 1 {
		if ret, ok := method.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			if table, ok := pkg.stringConstant(ret.Results[0], make(map[string]bool)); ok {
				return table, nil
			}
		}
	}
	return "", fmt.Errorf("%s.TableName cannot be resolved from source; use --from-model with its registered model", name)
}

// tableMethod 按 Go 的嵌入深度查找本包的 TableName；同层歧义时方法不会被提升。
func (pkg *modelPackage) tableMethod(name string) (*ast.FuncDecl, error) {
	seen := make(map[string]bool)
	for level := []string{name}; len(level) > 0; {
		var match *ast.FuncDecl
		var next []string
		var external string
		for _, current := range level {
			if method := pkg.methods[current]["TableName"]; method != nil {
				if match != nil {
					return nil, nil
				}
				match = method
			}
			if seen[current] {
				continue
			}
			seen[current] = true
			def, st := pkg.structDef(current)
			if st == nil {
				continue
			}
			for _, f := range st.Fields.List {
				if len(f.Names) > 0 {
					continue
				}
				expr := f.Type
				if ptr, ok := expr.(*ast.StarExpr); ok {
					expr = ptr.X
				}
				if sel, ok := expr.(*ast.SelectorExpr); ok {
					id, ok := sel.X.(*ast.Ident)
					if !ok {
						continue
					}
					p, _ := sourceImportPath(def.file, id.Name)
					// 这两个常见嵌入类型都有已知的方法集。
					qualified := p + "." + sel.Sel.Name
					if qualified != "gorm.io/gorm.Model" && qualified != "time.Time" {
						external = id.Name + "." + sel.Sel.Name
					}
				}
				if id, ok := expr.(*ast.Ident); ok && !seen[id.Name] {
					next = append(next, id.Name)
				}
			}
		}
		if match != nil {
			return match, nil
		}
		if external != "" {
			return nil, fmt.Errorf("%s embeds external type %s; its TableName method set is unknown, declare TableName or use --from-model with a registered model", name, external)
		}
		level = next
	}
	return nil, nil
}

func (pkg *modelPackage) stringConstant(expr ast.Expr, resolving map[string]bool) (string, bool) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return pkg.stringConstant(e.X, resolving)
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.Ident:
		if v := pkg.constants[e.Name]; v != nil && !resolving[e.Name] {
			resolving[e.Name] = true
			defer delete(resolving, e.Name)
			return pkg.stringConstant(v, resolving)
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			left, lok := pkg.stringConstant(e.X, resolving)
			right, rok := pkg.stringConstant(e.Y, resolving)
			return left + right, lok && rok
		}
	}
	return "", false
}

func sourceImportPath(file *ast.File, qualifier string) (string, error) {
	for _, spec := range file.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		name := path.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		} else if major, ok := strings.CutPrefix(name, "v"); ok {
			if _, err := strconv.Atoi(major); err == nil {
				name = path.Base(path.Dir(p))
			}
		}
		if name == qualifier {
			return p, nil
		}
	}
	return "", fmt.Errorf("cannot resolve import %q in model source; give the import an explicit alias", qualifier)
}
