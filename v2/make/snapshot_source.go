package make

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"gorm.io/gorm/schema"
)

// sourceSnapshot 只复制目标模型用到的类型。先分配版本化名称，再处理字段，
// 因而双向关联可以引用同一份历史快照。
type sourceSnapshot struct {
	*modelPackage
	prefix  string
	names   map[string]string
	pending []string
	imports map[string]string // 导入路径到快照中的包名
	tables  map[string]bool   // 关联模型需要保留原表名
}

func (pkg *modelPackage) render(root, prefix string) (snapshotSource, error) {
	s := sourceSnapshot{
		modelPackage: pkg, prefix: prefix,
		names: map[string]string{root: prefix}, pending: []string{root},
		tables:  make(map[string]bool),
		imports: map[string]string{"gorm.io/gorm": "gorm", "github.com/gtkit/migrate/v2/migration": "migration"},
	}
	var result snapshotSource
	var declarations strings.Builder
	for i := 0; i < len(s.pending); i++ {
		name := s.pending[i]
		t := pkg.types[name]
		for _, method := range []string{"Value", "Scan", "GormDataType", "GormDBDataType", "GormValue", "CreateClauses", "QueryClauses", "UpdateClauses", "DeleteClauses"} {
			if pkg.methods[name][method] != nil {
				return snapshotSource{}, fmt.Errorf("%s: %s.%s requires its compiled model; use --from-model with that model registered", t.path, name, method)
			}
		}
		if t.spec.TypeParams.NumFields() != 0 {
			return snapshotSource{}, fmt.Errorf("%s: cannot freeze generic model type %s", t.path, name)
		}
		if def, st := pkg.structDef(name); st != nil && !t.spec.Assign.IsValid() {
			// 字段采用声明文件的导入，关联键采用当前模型的类型名。
			def.spec = t.spec
			fields, err := s.fields(def, st)
			if err != nil {
				return snapshotSource{}, fmt.Errorf("%s: %s: %w", t.path, name, err)
			}
			if name == root {
				if len(fields) == 0 {
					return snapshotSource{}, fmt.Errorf("%s: model %s has no exported migration fields", t.path, root)
				}
				result.fields = strings.Join(fields, "\n")
				continue
			}
			fmt.Fprintf(&declarations, "\ntype %s struct {\n%s\n}\n", s.names[name], strings.Join(fields, "\n"))
			continue
		}
		underlying, err := s.fieldType(t, t.spec.Type)
		if err != nil {
			return snapshotSource{}, fmt.Errorf("%s: type %s: %w", t.path, name, err)
		}
		assign := ""
		if t.spec.Assign.IsValid() {
			assign = "= "
		}
		fmt.Fprintf(&declarations, "\ntype %s %s%s\n", s.names[name], assign, underlying)
	}
	for _, name := range s.pending[1:] {
		if s.tables[name] {
			table, err := pkg.tableName(name)
			if err != nil {
				return snapshotSource{}, err
			}
			fmt.Fprintf(&declarations, "\nfunc (%s) TableName() string { return %q }\n", s.names[name], table)
		}
	}
	result.declarations = declarations.String()
	result.imports = snapshotImports(s.imports)
	return result, nil
}

func (s *sourceSnapshot) fields(t sourceType, st *ast.StructType) ([]string, error) {
	var fields []string
	for _, field := range st.Fields.List {
		var names []string
		for _, id := range field.Names {
			if id.IsExported() {
				names = append(names, id.Name)
			}
		}
		embedded := len(field.Names) == 0
		if embedded {
			if name := embeddedName(field.Type); token.IsExported(name) {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			continue
		}
		var tag string
		if field.Tag != nil {
			tag, _ = strconv.Unquote(field.Tag.Value)
		}
		gormTag := strings.TrimSpace(reflect.StructTag(tag).Get("gorm"))
		if gormTag == "-" || gormTag == "-:all" {
			continue
		}
		settings := schema.ParseTagSetting(gormTag, ";")
		typ, err := s.fieldType(t, field.Type)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", names[0], err)
		}
		line := strings.Join(names, ", ") + " " + typ
		if embedded {
			// 同包类型已重命名，显式保留字段名和 GORM 嵌入选项。
			expr := field.Type
			if ptr, ok := expr.(*ast.StarExpr); ok {
				expr = ptr.X
			}
			if id, ok := expr.(*ast.Ident); ok && s.names[id.Name] != "" {
				if _, st := s.structDef(id.Name); st != nil && settings["EMBEDDED"] == "" {
					tag = addGORMSetting(tag, "embedded")
				}
			} else {
				line = typ
			}
		} else if related := s.relatedStruct(field.Type); related != "" && settings["EMBEDDED"] == "" && settings["SERIALIZER"] == "" && settings["TYPE"] == "" {
			s.tables[related] = true
			tag, err = s.associationTag(t, names, related, tag, settings)
			if err != nil {
				return nil, err
			}
		}
		if tag != "" {
			line += " " + tagLiteral(tag)
		}
		fields = append(fields, line)
	}
	return fields, nil
}

func (s *sourceSnapshot) fieldType(t sourceType, expr ast.Expr) (string, error) {
	switch e := expr.(type) {
	case *ast.Ident:
		if _, ok := s.types[e.Name]; ok {
			if s.names[e.Name] == "" {
				s.names[e.Name] = s.prefix + "_" + e.Name
				s.pending = append(s.pending, e.Name)
			}
			return s.names[e.Name], nil
		}
		if _, ok := types.Universe.Lookup(e.Name).(*types.TypeName); ok {
			return e.Name, nil
		}
		return "", fmt.Errorf("unknown type %s", e.Name)
	case *ast.StarExpr:
		inner, err := s.fieldType(t, e.X)
		return "*" + inner, err
	case *ast.ArrayType:
		length := ""
		if e.Len != nil {
			n, ok := e.Len.(*ast.BasicLit)
			if !ok || n.Kind != token.INT {
				return "", fmt.Errorf("snapshot array length must be an integer literal")
			}
			length = n.Value
		}
		elem, err := s.fieldType(t, e.Elt)
		return "[" + length + "]" + elem, err
	case *ast.MapType:
		key, err := s.fieldType(t, e.Key)
		if err != nil {
			return "", err
		}
		value, err := s.fieldType(t, e.Value)
		return "map[" + key + "]" + value, err
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok && e.Sel.IsExported() {
			pkg, err := s.importName(t.file, id.Name)
			return pkg + "." + e.Sel.Name, err
		}
	case *ast.StructType:
		fields, err := s.fields(t, e)
		return "struct {\n" + strings.Join(fields, "\n") + "\n}", err
	case *ast.InterfaceType:
		if e.Methods.NumFields() == 0 {
			return "any", nil
		}
	case *ast.ParenExpr:
		return s.fieldType(t, e.X)
	}
	return "", fmt.Errorf("unsupported snapshot type %T", expr)
}

// importName 合并不同源文件对同一包的别名，只导入快照字段实际用到的包。
func (s *sourceSnapshot) importName(file *ast.File, qualifier string) (string, error) {
	p, err := sourceImportPath(file, qualifier)
	if err != nil {
		return "", err
	}
	if name := s.imports[p]; name != "" {
		return name, nil
	}
	alias := qualifier
	used := slices.Collect(maps.Values(s.imports))
	for suffix := 2; slices.Contains(used, alias) || types.Universe.Lookup(alias) != nil || strings.HasPrefix(alias, s.prefix); suffix++ {
		alias = "pkg" + strconv.Itoa(suffix)
	}
	s.imports[p] = alias
	return alias, nil
}
