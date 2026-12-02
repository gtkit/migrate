package migration

import (
	"database/sql"
	"database/sql/driver"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func TestMySQLSchemaChanges(t *testing.T) {
	t.Parallel()
	column := MySQLColumn{
		Table: "accounts", Name: "email", Type: "VARCHAR(128)",
		NotNull: true, Default: new("''"), Comment: "邮箱'说明", After: "age",
	}
	index := MySQLIndex{Table: "accounts", Name: "uk_age_name", Columns: []string{"age", "name"}, Unique: true}
	tests := []struct {
		name string
		run  MigrateFunc
		want string
		fail bool
	}{
		{
			name: "添加列并保留属性和位置", run: column.Add,
			want: "ALTER TABLE `accounts` ADD COLUMN `email` VARCHAR(128) NOT NULL DEFAULT '' COMMENT '邮箱''说明' AFTER `age`, ALGORITHM=INPLACE, LOCK=NONE",
		},
		{
			name: "修改列", run: column.Modify,
			want: "ALTER TABLE `accounts` MODIFY COLUMN `email` VARCHAR(128) NOT NULL DEFAULT '' COMMENT '邮箱''说明'",
		},
		{name: "已有匹配列", run: (MySQLColumn{Table: "accounts", Name: "age", Type: "INT", NotNull: true, Default: new("0"), After: "id"}).Add},
		{name: "已有不同列", run: (MySQLColumn{Table: "accounts", Name: "age", Type: "VARCHAR(128)"}).Add, fail: true},
		{name: "缺少列类型", run: (MySQLColumn{Table: "accounts", Name: "age"}).Modify, fail: true},
		{
			name: "创建唯一复合索引", run: index.Create,
			want: "ALTER TABLE `accounts` ADD UNIQUE INDEX `uk_age_name` (`age`, `name`), ALGORITHM=INPLACE, LOCK=NONE",
		},
		{
			name: "删除匹配索引", run: (MySQLIndex{Table: "accounts", Name: "idx_age", Columns: []string{"age"}}).Drop,
			want: "ALTER TABLE `accounts` DROP INDEX `idx_age`, ALGORITHM=INPLACE, LOCK=NONE",
		},
		{name: "删除不存在的索引", run: index.Drop},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var statements []string
			pool := sql.OpenDB(&mysqlDDLTestConnector{
				ddl: matchingMySQLTable,
				exec: func(query string) (driver.Result, error) {
					statements = append(statements, query)
					return driver.RowsAffected(0), nil
				},
			})
			t.Cleanup(func() {
				if err := pool.Close(); err != nil {
					t.Error(err)
				}
			})
			db, err := gorm.Open(mysql.New(mysql.Config{Conn: pool, SkipInitializeWithVersion: true}), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := tt.run(db.WithContext(t.Context())); (err != nil) != tt.fail {
				t.Fatalf("schema change returned %v, want error %t", err, tt.fail)
			}
			if tt.want == "" {
				if len(statements) != 0 {
					t.Fatalf("unexpected SQL %q", statements)
				}
			} else if len(statements) != 1 || statements[0] != tt.want {
				t.Fatalf("executed %q, want one statement %q", statements, tt.want)
			}
		})
	}
}
