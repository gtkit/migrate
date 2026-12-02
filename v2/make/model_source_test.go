package make

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// Exercise the Cobra entry point with mutually referencing models in separate
// files. GORM itself checks the generated schema, including its foreign keys.
func TestCreateMigrationDiscoversModelSource(t *testing.T) {
	moduleDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	resetMakeTestState(t)
	t.Chdir(t.TempDir())
	const dir = "internal/models"
	fixtures := filepath.Join(moduleDir, "testdata", "discovery")
	if err := os.CopyFS(dir, os.DirFS(fixtures)); err != nil {
		t.Fatal(err)
	}
	writeSourceFixture(t, dir, "distractor_test.go", "package entities\ntype Profile struct{}")
	writeSourceFixture(t, dir, "inactive.go", "//go:build ignore\n\npackage entities\ntype Profile struct{}")

	executeMakeCommand(t, "migration", "create_user_profiles_table")
	files, err := filepath.Glob("database/migrations/*_create_user_profiles_table.go")
	if err != nil || len(files) != 1 {
		t.Fatalf("generated migration = %v (%v)", files, err)
	}
	name := filepath.Base(files[0])
	stamp := regexp.MustCompile(`^(\d{4}_\d{2}_\d{2}_\d{6})_create_user_profiles_table\.go$`).FindStringSubmatch(name)
	if stamp == nil {
		t.Fatalf("unexpected migration name %s", name)
	}
	snapshot := "UserProfileV" + strings.ReplaceAll(stamp[1], "_", "")
	content := readFile(t, files[0])
	for _, unwanted := range []string{"TODO", "/models\"", "private", "Ignored", "model code must never run"} {
		if strings.Contains(content, unwanted) {
			t.Errorf("unexpected %q in generated snapshot", unwanted)
		}
	}
	if got := readFile(t, filepath.Join(dir, "records.go")); got != readFile(t, filepath.Join(fixtures, "records.go")) {
		t.Fatal("existing model changed")
	}
	if _, err := os.Stat("internal/repository"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing model scaffolded a repository: %v", err)
	}

	// Compile the generated file in the current module and inspect its schema
	// with the consumer source absent from the migration's import graph.
	check := readFile(t, filepath.Join(moduleDir, "testdata", "discovery_schema_test.go"))
	check = strings.Replace(check, "generatedSnapshot{}", snapshot+"{}", 1)
	migration, err := filepath.Abs(files[0])
	if err != nil {
		t.Fatal(err)
	}
	testFile := filepath.Join(filepath.Dir(migration), "schema_test.go")
	writeSourceFixture(t, filepath.Dir(testFile), filepath.Base(testFile), check)
	cmd := exec.CommandContext(t.Context(), "go", "test", "-vet=off", "-count=1", "-timeout=1m", migration, testFile)
	cmd.Dir = moduleDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated migration schema: %v\n%s\n%s", err, out, content)
	}
}

func TestCreateMigrationRejectsModelSymlink(t *testing.T) {
	resetMakeTestState(t)
	t.Chdir(t.TempDir())
	writeSourceFixture(t, "elsewhere", "records.go", "package models\ntype Item struct { ID int }")
	if err := os.MkdirAll("internal/models", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../elsewhere/records.go", "internal/models/records.go"); err != nil {
		t.Fatal(err)
	}
	CmdMake.SetArgs([]string{"migration", "create_items_table"})
	if err := CmdMake.Execute(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("expected symlink error, got %v", err)
	}
	if _, err := os.Stat("database"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected output: %v", err)
	}
}

func TestCreateMigrationSourceSelection(t *testing.T) {
	for _, tc := range []struct {
		name, source, table, wantErr string
		strict                       bool
	}{
		{"gorm naming strategy", "type Person struct { ID uint; Email string }", "auth_person", "", true},
		{"derived struct", "type Base struct { ID uint; Email string }; type Person Base", "auth_person", "", true},
		{"gorm model embedding", "import orm \"gorm.io/gorm\"; type Person struct { orm.Model; Email string }", "auth_person", "", false},
		{"external table method", "import ext \"example.com/base\"; type Person struct { ext.Record; Email string }", "auth_person", "ext.Record", false},
		{"unrelated dynamic name", "type Person struct { Email string }; type Other struct{ID uint}; func (Other) TableName() string {return lookup()}", "auth_person", "", false},
		{"promoted table name", "type Base struct{ID uint}; func (Base) TableName() string{return \"items\"}; type Item struct{Base}", "items", "matches both", false},
		{"missing strict", "type Other struct { ID uint }", "auth_person", "auth_person", true},
		{"ambiguous", "type A struct {ID int}; func (A) TableName() string {return \"items\"}; type B struct {ID int}; func (*B) TableName() string{return \"items\"}", "items", "matches both", false},
		{"wrong physical table", "type Item struct {ID int}; func (Item) TableName() string{return \"other\"}", "items", "different table", false},
		{"dynamic", "type Item struct {ID int}; func (Item) TableName() string{return lookup()}", "items", "Item.TableName", false},
		{"unrenderable", "type Item struct { Value Missing }; func (Item) TableName() string{return \"items\"}", "items", "field Value", false},
		{"database method", "type Money int64; func (Money) GormDataType() string{return \"money\"}; type Item struct { Price Money }; func (Item) TableName() string{return \"items\"}", "items", "Money.GormDataType", false},
		{"malformed", "type Item struct {", "items", "parse model source", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetMakeTestState(t)
			t.Chdir(t.TempDir())
			SetConfig(Config{DB: &gorm.DB{Config: &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "auth_", SingularTable: true}}}})
			writeSourceFixture(t, "entities", "records.go", "package entities\n"+tc.source)
			args := []string{"--model-dir", "entities", "migration", "create_" + tc.table + "_table"}
			if tc.strict {
				args = append(args, "--from-model")
			}
			CmdMake.SetArgs(args)
			err := CmdMake.Execute()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				files, err := filepath.Glob("database/migrations/*_create_" + tc.table + "_table.go")
				if err != nil || len(files) != 1 || !strings.Contains(readFile(t, files[0]), "Email") {
					t.Fatalf("wrong migration %v (%v)", files, err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %v, want %q", err, tc.wantErr)
				}
				if _, err := os.Stat("database"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected migration directory: %v", err)
				}
			}
			if _, err := os.Stat("internal"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected scaffolding: %v", err)
			}
		})
	}
}

func writeSourceFixture(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
