package migrationcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckDir(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		file string
		code string
		want string
	}{
		{
			name: "结构体和注释",
			file: "create_users.go",
			code: "package migrations\n// 旧版曾使用 CREATE TABLE。\n" +
				"type user struct { Email string `gorm:\"type:varchar(64);index\"` }\n" +
				"func up(db *gorm.DB) error { return db.Migrator().CreateTable(&user{}) }\n",
		},
		{
			name: "含注释的 DDL",
			file: "alter_users.go",
			code: "package migrations\nconst statement = `/* 说明 */ aLtEr/* 列变更 */ TABLE users\nADD COLUMN email text`\n",
			want: "alter_users.go:2:19: raw SQL",
		},
		{
			name: "MySQL 版本注释",
			file: "users.go",
			code: "package migrations\nconst statement = `/*!80000 CREATE TABLE users(id INT) */`\n",
			want: "users.go:2:19: raw SQL",
		},
		{
			name: "拼接字面量",
			file: "create_users.go",
			code: "package migrations\nconst statement = \"CRE\" + (\"ATE TABLE users\"" + " + \" (id int)\")\n",
			want: "create_users.go:2:19: raw SQL",
		},
		{
			name: "直接 SQL 调用",
			file: "more/users.go",
			code: "package migrations\nfunc up(db *gorm.DB, statement string) error { return db.Exec(statement).Error }\n",
			want: "users.go:2:58: Exec is forbidden",
		},
		{
			name: "数据变更语句",
			file: "data.go",
			code: "package migrations\nconst statement = \"UPDATE users SET active = 1\"\n",
			want: "data.go:2:19: raw SQL",
		},
		{
			name: "SQL 文件",
			file: "more/schema.SQL",
			code: "CREATE TABLE users (id INT);",
			want: "schema.SQL:1:1: SQL migration files are forbidden",
		},
		{
			name: "测试样例不属于应用迁移",
			file: "testdata/schema.sql",
			code: "CREATE TABLE users (id INT);",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, tt.file)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tt.code), 0o600); err != nil {
				t.Fatal(err)
			}
			err := CheckDir(dir)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("CheckDir() = %v, want diagnostic containing %q", err, tt.want)
			}
		})
	}
}
