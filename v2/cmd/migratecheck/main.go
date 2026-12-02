// Command migratecheck 在应用构建前拒绝迁移源码中的原生 SQL。
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/gtkit/migrate/v2/internal/migrationcheck"
)

func main() {
	dir := flag.String("dir", "database/migrations", "migration source directory")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := migrationcheck.CheckDir(*dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
