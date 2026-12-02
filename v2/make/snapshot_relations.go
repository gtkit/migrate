package make

import (
	"fmt"
	"go/ast"
	"reflect"
	"strconv"

	"gorm.io/gorm/schema"
)

// relatedStruct 透过指针、切片和类型别名解析关联模型。
func (s *sourceSnapshot) relatedStruct(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return s.relatedStruct(e.X)
	case *ast.ArrayType:
		return s.relatedStruct(e.Elt)
	case *ast.Ident:
		if _, st := s.structDef(e.Name); st != nil {
			t := s.types[e.Name]
			if t.spec.Assign.IsValid() {
				return s.relatedStruct(t.spec.Type)
			}
			return e.Name
		}
	}
	return ""
}

// associationTag 固定 GORM 根据 Go 类型名推导的外键，使快照重命名后仍使用原列。
func (s *sourceSnapshot) associationTag(owner sourceType, names []string, related, tag string, settings map[string]string) (string, error) {
	if settings["MANY2MANY"] != "" {
		if settings["JOINFOREIGNKEY"] == "" || settings["JOINREFERENCES"] == "" {
			return "", fmt.Errorf("field %s: specify joinForeignKey and joinReferences to freeze the join table column names", names[0])
		}
		return tag, nil
	}
	if settings["FOREIGNKEY"] != "" || settings["POLYMORPHIC"] != "" {
		return tag, nil
	}
	// belongs-to 按字段名推导外键，字段名在快照中保留。
	hasID := func(t sourceType, stem string) string {
		st, ok := t.spec.Type.(*ast.StructType)
		if ok {
			for _, f := range st.Fields.List {
				for _, id := range f.Names {
					if id.Name == stem+"ID" || id.Name == stem+"Id" {
						return id.Name
					}
				}
			}
		}
		return ""
	}
	if fk := hasID(s.types[related], owner.spec.Name.Name); fk != "" && owner.spec.Name.Name != related {
		if settings["REFERENCES"] == "" && s.conventionalPrimaryKey(owner.spec.Name.Name, make(map[string]bool)) {
			return addGORMSetting(tag, "foreignKey:"+fk), nil
		}
		return "", fmt.Errorf("field %s: specify foreignKey for the referenced primary key", names[0])
	}
	for _, field := range names {
		if hasID(owner, field) == "" {
			return "", fmt.Errorf("field %s: specify foreignKey to freeze the association between %s and %s", field, owner.spec.Name, related)
		}
	}
	return tag, nil
}

// 自定义主键会改变 GORM 的默认外键。仅在可见主键声明均遵循 ID 约定时使用默认值。
func (s *sourceSnapshot) conventionalPrimaryKey(name string, visiting map[string]bool) bool {
	if visiting[name] {
		return false
	}
	visiting[name] = true
	defer delete(visiting, name)
	_, st := s.structDef(name)
	if st == nil {
		return false
	}
	for _, field := range st.Fields.List {
		var settings map[string]string
		if field.Tag != nil {
			tag, _ := strconv.Unquote(field.Tag.Value)
			settings = schema.ParseTagSetting(reflect.StructTag(tag).Get("gorm"), ";")
		}
		if settings["PRIMARYKEY"] != "" || settings["PRIMARY_KEY"] != "" {
			if len(field.Names) != 1 || field.Names[0].Name != "ID" {
				return false
			}
		}
		if len(field.Names) == 0 || settings["EMBEDDED"] != "" {
			if !s.conventionalPrimaryKey(embeddedName(field.Type), visiting) {
				return false
			}
		}
	}
	return true
}
