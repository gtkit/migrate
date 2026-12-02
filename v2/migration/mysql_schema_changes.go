package migration

import (
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

const onlineMySQLDDL = ", ALGORITHM=INPLACE, LOCK=NONE"

// MySQLColumn 保存特定迁移版本的列定义。
// Type 和 Default 表示列类型和默认值表达式。Default 为 nil 时省略默认值。
// After 用于指定加列时的位置。执行期间应保持定义不变。
type MySQLColumn struct {
	_       struct{} // 跨包初始化使用字段名，便于兼容地新增字段。
	Table   string
	Name    string
	Type    string
	NotNull bool
	Default *string
	Comment string
	After   string
}

// Add 添加列。已有列的定义和位置一致时直接返回。
func (c MySQLColumn) Add(db *gorm.DB) error {
	statement, err := c.columnAlter(db, "ADD COLUMN ", true)
	if err != nil {
		return err
	}
	if c.After != "" {
		statement += " AFTER " + quoteMySQLDDLName(c.After)
	}
	statement += onlineMySQLDDL
	exists, err := MySQLAddColumnMatches(db, c.Table, c.Name, statement)
	if err != nil || exists {
		return err
	}
	return db.Exec(statement).Error
}

// Modify 替换列定义，具体变更算法由 MySQL 选择。
func (c MySQLColumn) Modify(db *gorm.DB) error {
	statement, err := c.columnAlter(db, "MODIFY COLUMN ", true)
	if err != nil {
		return err
	}
	return db.Exec(statement).Error
}

// Drop 删除已存在的列。
func (c MySQLColumn) Drop(db *gorm.DB) error {
	statement, err := c.columnAlter(db, "DROP COLUMN ", false)
	if err != nil {
		return err
	}
	if !db.Migrator().HasColumn(c.Table, c.Name) {
		return nil
	}
	return db.Exec(statement + onlineMySQLDDL).Error
}

func (c MySQLColumn) columnAlter(db *gorm.DB, action string, withType bool) (string, error) {
	if err := requireMySQLSchemaChange(db, c.Table, c.Name); err != nil {
		return "", err
	}
	statement := "ALTER TABLE " + quoteMySQLDDLName(c.Table) + " " + action + quoteMySQLDDLName(c.Name)
	if !withType {
		return statement, nil
	}
	columnType := strings.TrimSpace(c.Type)
	if columnType == "" {
		return "", fmt.Errorf("missing type for MySQL column %s.%s", c.Table, c.Name)
	}
	statement += " " + columnType
	if c.NotNull {
		statement += " NOT NULL"
	}
	if c.Default != nil {
		statement += " DEFAULT " + *c.Default
	}
	if c.Comment != "" {
		statement += " COMMENT '" + strings.ReplaceAll(c.Comment, "'", "''") + "'"
	}
	return statement, nil
}

// MySQLIndex 保存特定迁移版本的索引定义。Columns 按索引中的顺序排列。
// 只提供表名和索引名时可删索引。执行期间应保持定义不变。
type MySQLIndex struct {
	_       struct{} // 跨包初始化使用字段名，便于兼容地新增字段。
	Table   string
	Name    string
	Columns []string
	Unique  bool
}

// Create 创建索引。已有索引定义一致时直接返回。
func (i MySQLIndex) Create(db *gorm.DB) error {
	if err := requireMySQLSchemaChange(db, i.Table, i.Name); err != nil {
		return err
	}
	exists, err := MySQLIndexMatches(db, i.Table, i.Name, i.Unique, i.Columns...)
	if err != nil || exists {
		return err
	}
	columns := make([]string, len(i.Columns))
	for n, column := range i.Columns {
		columns[n] = quoteMySQLDDLName(column)
	}
	kind := "INDEX"
	if i.Unique {
		kind = "UNIQUE INDEX"
	}
	statement := "ALTER TABLE " + quoteMySQLDDLName(i.Table) + " ADD " + kind + " " +
		quoteMySQLDDLName(i.Name) + " (" + strings.Join(columns, ", ") + ")" + onlineMySQLDDL
	return db.Exec(statement).Error
}

// Drop 删除已存在的索引。提供 Columns 时先核对定义。
func (i MySQLIndex) Drop(db *gorm.DB) error {
	if err := requireMySQLSchemaChange(db, i.Table, i.Name); err != nil {
		return err
	}
	if len(i.Columns) > 0 {
		exists, err := MySQLIndexMatches(db, i.Table, i.Name, i.Unique, i.Columns...)
		if err != nil || !exists {
			return err
		}
	} else if !db.Migrator().HasIndex(i.Table, i.Name) {
		return nil
	}
	statement := "ALTER TABLE " + quoteMySQLDDLName(i.Table) + " DROP INDEX " +
		quoteMySQLDDLName(i.Name) + onlineMySQLDDL
	return db.Exec(statement).Error
}

func requireMySQLSchemaChange(db *gorm.DB, table, name string) error {
	if db == nil || db.Config == nil || db.Dialector == nil || db.Name() != "mysql" {
		return errors.New("schema change requires a MySQL connection")
	}
	if strings.TrimSpace(table) == "" || strings.TrimSpace(name) == "" {
		return errors.New("schema change requires a table and object name")
	}
	return nil
}
