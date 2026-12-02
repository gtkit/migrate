package make

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gtkit/migrate/v2/console"
	"github.com/gtkit/stringx"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// CmdMakeMigration 生成迁移文件。建表时复用已有模型，模型缺失时生成脚手架。
var CmdMakeMigration = &cobra.Command{
	Use:   "migration",
	Short: "Create a migration file, example: make migration add_users_table",
	RunE:  runMakeMigration,
	Args:  cobra.ExactArgs(1),
}

func init() {
	// --after 指定新列的位置，也可用于有完整原列定义的删列回滚。
	CmdMakeMigration.Flags().String("after", "", "For `add_*` migrations: place the new column AFTER this column (MySQL AFTER clause)")
	CmdMakeMigration.Flags().String("type", "", "Column type for `add_*`/`modify_*`/`drop_column_*` migrations, e.g. 'VARCHAR(128)'; generates a complete definition instead of a TODO placeholder")
	CmdMakeMigration.Flags().Bool("not-null", false, "With --type: add NOT NULL to the column definition")
	CmdMakeMigration.Flags().String("default", "", "With --type: DEFAULT expression, e.g. \"''\" or 0")
	CmdMakeMigration.Flags().String("comment", "", "With --type: column COMMENT")
	CmdMakeMigration.Flags().Bool("from-model", false, "For `create_*` migrations: require an existing model for this table and skip scaffolding")
	CmdMakeMigration.Flags().Bool("unique", false, "For `add_index_*` migrations: create a UNIQUE index")
	CmdMakeMigration.Flags().String("table", "", "Table name for ambiguous column or index migration names containing `_to_`/`_from_`/`_of_` more than once")
	CmdMakeMigration.Flags().String("index-name", "", "For `add_index_*`/`drop_index_*` migrations: index name (default idx_<table>_<columns>)")
	CmdMakeMigration.Flags().String("columns", "", "For `add_index_*`/`drop_index_*` migrations: comma-separated columns of a composite index (overrides the column parsed from the migration name)")
}

func runMakeMigration(cmd *cobra.Command, args []string) error {
	cfg := resolveConfig(cmd)
	explicitTable, _ := cmd.Flags().GetString("table")
	parsed, err := parseMigrationName(args[0], strings.TrimSpace(explicitTable))
	if err != nil {
		return err
	}
	action, objectName := parsed.action, parsed.objectName
	tableName, columnName := parsed.tableName, parsed.columnName
	fromModel, err := cmd.Flags().GetBool("from-model")
	if err != nil {
		return err
	}

	timeStr := time.Now().UTC().Format("2006_01_02_150405")
	fileName := timeStr + "_" + args[0]
	extra := map[string]string{"{{FileName}}": fileName}
	var scaffold bool

	// 所有校验与源码生成先于任何落盘，失败不留孤儿文件.
	switch action {
	case "create":
		// 自包含的表结构快照（不引用业务 model），需要一个唯一的快照 struct 名。
		snapshotName := stringx.Singular(stringx.ToCamel(tableName)) + "V" + strings.ReplaceAll(timeStr, "_", "")
		snapshot, found, err := createSnapshot(cfg, tableName, snapshotName, fromModel)
		if err != nil {
			return err
		}
		scaffold = !found
		if scaffold {
			if cfg.ProjectName, err = resolveProjectName(cfg); err != nil {
				return err
			}
		}
		extra["{{SnapshotStruct}}"] = snapshotName
		extra["{{SnapshotImports}}"] = snapshot.imports
		extra["{{SnapshotFields}}"] = snapshot.fields
		extra["{{SnapshotTypes}}"] = snapshot.declarations
	case "rename":
		if err := rejectFlags(cmd.Flags(), "rename_*", "after", "type", "not-null", "default", "comment",
			"from-model", "unique", "table", "index-name", "columns"); err != nil {
			return err
		}
		extra["{{NewTableName}}"] = parsed.newTableName
	case "add", "modify":
		if objectName == "index" {
			spec, err := resolveIndexSpec(cmd, "add_index_*", tableName, columnName)
			if err != nil {
				return err
			}
			extra["{{IndexSpec}}"] = spec.source(tableName, true)
			break
		}
		ignored := []string{"unique", "index-name", "columns"}
		if action == "modify" {
			ignored = append(ignored, "after")
		}
		if err := rejectFlags(cmd.Flags(), action+"_*", ignored...); err != nil {
			return err
		}
		column, complete, err := columnSpecSource(cmd.Flags(), tableName, columnName)
		if err != nil {
			return err
		}
		extra["{{ColumnSpec}}"] = column
		extra["{{ColumnTodo}}"] = ""
		if !complete {
			extra["{{ColumnTodo}}"] = "\t// TODO: 在列定义中填写 Type 和所需约束。\n"
		}
	case "drop":
		switch objectName {
		case "column":
			flags := cmd.Flags()
			typ, _ := flags.GetString("type")
			if strings.TrimSpace(typ) == "" {
				if err := rejectFlags(flags, "drop_column_* without --type", "not-null", "default", "comment", "after"); err != nil {
					return err
				}
			} else if err := rejectFlags(flags, "add_<column>_*", "unique", "index-name", "columns"); err != nil {
				return err
			}
			column, complete, err := columnSpecSource(flags, tableName, columnName)
			if err != nil {
				return err
			}
			extra["{{ColumnSpec}}"] = column
			extra["{{DropRegistration}}"] = dropRegistration(fileName, "column", "Add", complete)
		case "index":
			spec, err := resolveIndexSpec(cmd, "drop_index_*", tableName, columnName)
			if err != nil {
				return err
			}
			extra["{{IndexSpec}}"] = spec.source(tableName, spec.ColumnsGiven)
			extra["{{DropRegistration}}"] = dropRegistration(fileName, "index", "Create", spec.ColumnsGiven)
		}
	}

	model := newModel(cfg, tableName, columnName)
	model.TableName = tableName
	if scaffold {
		if err := generateModelScaffold(cfg, model); err != nil {
			return err
		}
	}
	if err := createFileFromStub(migrationDocFilePath(cfg), "migration_doc", model, writeSkipIfExists, nil); err != nil {
		return err
	}
	if err := createFileFromStub(migrationFilePath(cfg, fileName), migrationStubName(action, objectName), model, writeFailIfExists, extra); err != nil {
		return err
	}

	if action == "rename" {
		console.Success("Migration file created. Use `migrate up` to run.")
	} else {
		console.Success("Migration file created. After modifying it, use `migrate up` to run.")
	}
	return nil
}

// indexSpec 是加索引和删索引共用的定义。
type indexSpec struct {
	Name         string
	Columns      []string
	Unique       bool
	ColumnsGiven bool // 是否显式给出了 --columns（删索引据此决定 down 能否重建）
}

// resolveIndexSpec 解析并校验 --unique、--index-name 和 --columns。
func resolveIndexSpec(cmd *cobra.Command, kindLabel, tableName, columnName string) (indexSpec, error) {
	flags := cmd.Flags()
	if err := rejectFlags(flags, kindLabel, "type", "not-null", "default", "comment", "after"); err != nil {
		return indexSpec{}, err
	}

	spec := indexSpec{}
	columns := []string{columnName}
	if raw, _ := flags.GetString("columns"); strings.TrimSpace(raw) != "" {
		columns = nil
		for c := range strings.SplitSeq(raw, ",") {
			if c = strings.TrimSpace(c); c != "" {
				columns = append(columns, c)
			}
		}
		if len(columns) == 0 {
			return indexSpec{}, errors.New("--columns must list at least one column")
		}
		spec.ColumnsGiven = true
	}
	for _, c := range columns {
		if err := validateIdentifier("column name", c); err != nil {
			return indexSpec{}, err
		}
	}

	name, _ := flags.GetString("index-name")
	if spec.Name = strings.TrimSpace(name); spec.Name == "" {
		// 与 GORM 默认命名策略一致：从 model tag 建表与本迁移产出的索引名可以对上.
		spec.Name = "idx_" + tableName + "_" + strings.Join(columns, "_")
	}
	if err := validateIdentifier("index name", spec.Name); err != nil {
		return indexSpec{}, fmt.Errorf("%w; pass --index-name to override it", err)
	}

	spec.Columns = columns
	spec.Unique, _ = flags.GetBool("unique")
	return spec, nil
}

func (spec indexSpec) source(tableName string, defined bool) string {
	fields := fmt.Sprintf("Table: %q, Name: %q", tableName, spec.Name)
	if defined {
		columns := make([]string, len(spec.Columns))
		for i, column := range spec.Columns {
			columns[i] = strconv.Quote(column)
		}
		fields += ", Columns: []string{" + strings.Join(columns, ", ") + "}"
		if spec.Unique {
			fields += ", Unique: true"
		}
	}
	return "migration.MySQLIndex{" + fields + "}"
}

// rejectFlags 拒绝与当前迁移形态无关的 flag：写了却被静默忽略比报错危险.
func rejectFlags(flags *pflag.FlagSet, kind string, names ...string) error {
	for _, name := range names {
		if flags.Changed(name) {
			return fmt.Errorf("--%s does not apply to %s migrations", name, kind)
		}
	}
	return nil
}

// columnSpecSource 将列选项写成 Go 结构体字面量。缺少类型时标记为待补全。
func columnSpecSource(flags *pflag.FlagSet, tableName, columnName string) (string, bool, error) {
	typ, _ := flags.GetString("type")
	notNull, _ := flags.GetBool("not-null")
	def, _ := flags.GetString("default")
	comment, _ := flags.GetString("comment")
	after, _ := flags.GetString("after")

	typ = strings.TrimSpace(typ)
	if typ == "" && (notNull || flags.Changed("default") || comment != "") {
		return "", false, errors.New("--not-null, --default and --comment require --type")
	}
	fields := fmt.Sprintf("Table: %q, Name: %q", tableName, columnName)
	if typ != "" {
		fields += fmt.Sprintf(", Type: %q", typ)
	}
	if notNull {
		fields += ", NotNull: true"
	}
	if flags.Changed("default") {
		fields += fmt.Sprintf(", Default: new(%q)", def)
	}
	if comment != "" {
		fields += fmt.Sprintf(", Comment: %q", comment)
	}
	if after != "" {
		if err := validateIdentifier("column name", after); err != nil {
			return "", false, err
		}
		fields += fmt.Sprintf(", After: %q", after)
	}
	return "migration.MySQLColumn{" + fields + "}", typ != "", nil
}

// dropRegistration 按定义是否完整注册删除及恢复操作。
func dropRegistration(fileName, object, recreate string, reversible bool) string {
	if !reversible {
		return fmt.Sprintf("\tmigration.AddIrreversible(%q, %s.Drop, %q)", fileName, object,
			fmt.Sprintf("fill in the %s recreation for %s manually", object, fileName))
	}
	comment := ""
	if object == "column" {
		comment = "\t// 反向迁移只重建列结构，已删除的数据无法恢复。\n"
	}
	return comment + fmt.Sprintf("\tmigration.Add(%q, %s.Drop, %s.%s)", fileName, object, object, recreate)
}

type migrationName struct {
	action       string
	objectName   string
	tableName    string
	columnName   string
	newTableName string
}

func parseMigrationName(arg, explicitTable string) (migrationName, error) {
	action, rest, found := strings.Cut(arg, "_")
	if !found {
		return migrationName{}, fmt.Errorf("invalid migration name: %s", arg)
	}

	switch action {
	case "add", "drop", "update", "create", "modify", "rename":
	default:
		return migrationName{}, fmt.Errorf("invalid action: %s (expected: add, drop, update, create, modify, rename)", action)
	}

	// rest 形如 <body>_table，先剥掉固定后缀.
	body, found := strings.CutSuffix(rest, "_table")
	if !found {
		return migrationName{}, fmt.Errorf("invalid migration suffix in %s (expected: *_table)", arg)
	}

	parsed := migrationName{action: action}
	switch action {
	case "add":
		target, table, err := cutSeparator(body, "_to_", arg, explicitTable)
		if err != nil {
			return migrationName{}, err
		}
		parsed.tableName = table
		switch {
		case strings.HasPrefix(target, "unique_index_"):
			// 与 add_index_* 表达同一件事，不提供第二种写法；报错指引而非静默当成列名.
			return migrationName{}, fmt.Errorf(
				"invalid add migration name: %s (use add_index_<column>_to_<table>_table with --unique for a unique index)", arg)
		case strings.HasPrefix(target, "index_"):
			parsed.columnName = strings.TrimPrefix(target, "index_")
			parsed.objectName = "index"
		default:
			parsed.columnName = target
			parsed.objectName = "column"
		}
		if parsed.columnName == "" {
			return migrationName{}, fmt.Errorf("could not parse column name from: %s", arg)
		}
	case "drop":
		if !strings.Contains(body, "_from_") {
			parsed.tableName = body
			parsed.objectName = "table"
			break
		}
		target, table, err := cutSeparator(body, "_from_", arg, explicitTable)
		if err != nil {
			return migrationName{}, err
		}
		parsed.tableName = table
		switch {
		case strings.HasPrefix(target, "index_"):
			parsed.columnName = strings.TrimPrefix(target, "index_")
			parsed.objectName = "index"
		case strings.HasPrefix(target, "column_"):
			parsed.columnName = strings.TrimPrefix(target, "column_")
			parsed.objectName = "column"
		default:
			return migrationName{}, fmt.Errorf("invalid drop migration name: %s (expected drop_column_* or drop_index_*)", arg)
		}
	case "modify":
		column, table, err := cutSeparator(body, "_of_", arg, explicitTable)
		if err != nil {
			return migrationName{}, err
		}
		parsed.columnName = column
		parsed.tableName = table
		parsed.objectName = "column"
	case "create", "update":
		parsed.tableName = body
		parsed.objectName = "table"
	case "rename":
		source, destination, ok := strings.Cut(body, "_to_")
		if !ok || strings.LastIndex(body, "_to_") != len(source) {
			return migrationName{}, fmt.Errorf("rename migration name %s must contain one _to_ separator", arg)
		}
		if err := validateIdentifier("new table name", destination); err != nil {
			return migrationName{}, fmt.Errorf("%s in %s", err, arg)
		}
		if source == destination {
			return migrationName{}, fmt.Errorf("rename requires different table names in %s", arg)
		}
		parsed.tableName = source
		parsed.newTableName = destination
		parsed.objectName = "table"
	}

	if err := validateIdentifier("table name", parsed.tableName); err != nil {
		return migrationName{}, fmt.Errorf("%s in %s", err, arg)
	}
	if parsed.columnName != "" {
		if err := validateIdentifier("column name", parsed.columnName); err != nil {
			return migrationName{}, fmt.Errorf("%s in %s", err, arg)
		}
	}

	return parsed, nil
}

// cutSeparator 按 sep 把迁移名主体切成"目标 + 表名".
// sep 出现多次时无法判断哪一段是表名——列名可能自带分隔符（reply_to_id），
// 表名同样可能（order_to_shipment）——任何一种猜法都会在另一种场景静默切错，
// 故直接报错并指引用 --table 显式消歧；给了 --table 就按它剥离后缀，不再猜.
func cutSeparator(body, sep, arg, explicitTable string) (target, table string, err error) {
	if explicitTable != "" {
		prefix, ok := strings.CutSuffix(body, sep+explicitTable)
		if !ok {
			return "", "", fmt.Errorf(
				"migration name %s does not end with %q before the table suffix; --table %s does not match", arg, sep, explicitTable)
		}
		if prefix == "" {
			return "", "", fmt.Errorf("could not parse the target name from: %s", arg)
		}
		return prefix, explicitTable, nil
	}

	switch strings.Count(body, sep) {
	case 0:
		return "", "", fmt.Errorf("invalid migration name: %s (expected <action>_<name>%s<table>_table)", arg, sep)
	case 1:
		target, table, _ = strings.Cut(body, sep)
		return target, table, nil
	default:
		return "", "", fmt.Errorf(
			"ambiguous migration name %s: %q appears more than once, so the table name cannot be inferred; pass --table <table> to disambiguate", arg, sep)
	}
}

// identifierPattern 是拼入 SQL 的表名、列名、索引名白名单.
var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// maxIdentifierLen 是 MySQL 标识符长度上限；超长的名字生成出来也执行不了，生成期即拒绝.
const maxIdentifierLen = 64

// validateIdentifier 校验将被拼入 SQL 的标识符：非法字符（空格、反引号、分号等）
// 会产出编译不过或执行必错的迁移文件，生成期直接报错优于静默落盘.
func validateIdentifier(kind, name string) error {
	if !identifierPattern.MatchString(name) {
		return fmt.Errorf("invalid %s %q: only letters, digits and underscores are allowed, and it must not start with a digit", kind, name)
	}
	if len(name) > maxIdentifierLen {
		return fmt.Errorf("invalid %s %q: %d chars exceeds the MySQL identifier limit of %d", kind, name, len(name), maxIdentifierLen)
	}
	return nil
}

// migrationStubName 按 action 与对象类型选择模板；action 已由 parseMigrationName 校验.
func migrationStubName(action, objectName string) string {
	switch action {
	case "create":
		return "migration_create"
	case "rename":
		return "migration_rename"
	case "add":
		if objectName == "index" {
			return "addindex"
		}
		return "migration_add"
	case "modify":
		return "modifycolumn"
	case "drop":
		switch objectName {
		case "index":
			return "dropindex"
		case "column":
			return "dropcolumn"
		default:
			return "migration_drop"
		}
	default:
		return "migration_update"
	}
}
