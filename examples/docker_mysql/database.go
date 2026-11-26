package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	driver "github.com/go-sql-driver/mysql"
)

const demoSchema = "sql_gunyu_demo"

//go:embed seed.sql
var seedSQL string

type demoDatabase struct {
	dir     string
	socket  string
	process *os.Process
	done    chan struct{}
	waitErr error // read after done closes
}

func startMySQL(ctx context.Context) (*demoDatabase, error) {
	dir, err := os.MkdirTemp("", "sql-gunyu-")
	if err != nil {
		return nil, fmt.Errorf("create private MySQL directory: %w", err)
	}
	db := &demoDatabase{dir: dir, socket: filepath.Join(dir, "mysql.sock"), done: make(chan struct{})}
	args := []string{
		"--no-defaults",
		"--datadir=" + filepath.Join(dir, "data"),
		"--socket=" + db.socket,
		"--pid-file=" + filepath.Join(dir, "mysql.pid"),
		"--skip-networking",
		"--mysqlx=OFF",
		"--skip-log-bin",
		"--performance-schema=OFF",
		"--local-infile=OFF",
		"--secure-file-priv=NULL",
		"--innodb-buffer-pool-size=32M",
		"--innodb-redo-log-capacity=32M",
		"--max-connections=12",
		"--table-open-cache=128",
	}
	init := exec.CommandContext(ctx, "mysqld", append(args, "--initialize-insecure")...)
	init.Stdout, init.Stderr = os.Stdout, os.Stderr
	if err := init.Run(); err != nil {
		db.close()
		return nil, fmt.Errorf("initialize disposable MySQL: %w", err)
	}

	cmd := exec.Command("mysqld", args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		db.close()
		return nil, fmt.Errorf("start disposable MySQL: %w", err)
	}
	db.process = cmd.Process
	go func() {
		db.waitErr = cmd.Wait()
		close(db.done)
	}()
	return db, nil
}

func (db *demoDatabase) close() {
	if db.process != nil {
		_ = db.process.Signal(syscall.SIGTERM)
		select {
		case <-db.done:
		case <-time.After(5 * time.Second):
			_ = db.process.Kill()
			<-db.done
		}
	}
	if err := os.RemoveAll(db.dir); err != nil {
		fmt.Fprintf(os.Stderr, "remove disposable MySQL directory: %v\n", err)
	}
}

func (db *demoDatabase) seed(ctx context.Context) (string, []demoTable, error) {
	cfg := driver.NewConfig()
	cfg.User, cfg.Net, cfg.Addr = "root", "unix", db.socket
	cfg.Timeout = time.Second
	cfg.MultiStatements = true // trusted, embedded seed SQL only
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return "", nil, fmt.Errorf("open MySQL initializer: %w", err)
	}
	defer admin.Close()

	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err = admin.PingContext(ctx); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return "", nil, fmt.Errorf("wait for MySQL: %w", ctx.Err())
		case <-db.done:
			return "", nil, fmt.Errorf("MySQL stopped during startup (status: %v)", db.waitErr)
		case <-ticker.C:
		}
	}

	if _, err := admin.ExecContext(ctx, seedSQL); err != nil {
		return "", nil, fmt.Errorf("seed MySQL demo tables: %w", err)
	}
	var random [24]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", nil, fmt.Errorf("generate demo account password: %w", err)
	}
	password := hex.EncodeToString(random[:])
	if _, err := admin.ExecContext(ctx, "CREATE USER 'demo_reader'@'localhost' IDENTIFIED BY '"+password+"'"); err != nil {
		return "", nil, errors.New("create the read-only demo account")
	}
	if _, err := admin.ExecContext(ctx, "GRANT SELECT ON sql_gunyu_demo.* TO 'demo_reader'@'localhost'"); err != nil {
		return "", nil, fmt.Errorf("grant read-only demo access: %w", err)
	}

	cfg.User, cfg.Passwd, cfg.DBName = "demo_reader", password, demoSchema
	cfg.MultiStatements = false
	cfg.ParseTime = true // The Agent scans MySQL catalog timestamps as time.Time.
	cfg.ReadTimeout, cfg.WriteTimeout = 8*time.Second, 2*time.Second
	dsn := cfg.FormatDSN()
	reader, err := sql.Open("mysql", dsn)
	if err != nil {
		return "", nil, fmt.Errorf("open seeded demo: %w", err)
	}
	defer reader.Close()
	tables, err := loadDemoTables(ctx, reader)
	if err != nil {
		return "", nil, err
	}
	return dsn, tables, nil
}

type demoTable struct {
	Name    string
	Count   int
	DDL     string
	Columns []string
	Samples [][]string
}

var demoTableNames = []string{"customers", "products", "orders", "order_items"}

func loadDemoTables(ctx context.Context, db *sql.DB) ([]demoTable, error) {
	tables := make([]demoTable, 0, len(demoTableNames))
	for _, name := range demoTableNames {
		var table demoTable
		if err := db.QueryRowContext(ctx, "SHOW CREATE TABLE "+name).Scan(&table.Name, &table.DDL); err != nil {
			return nil, fmt.Errorf("read schema for %s: %w", name, err)
		}
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+name).Scan(&table.Count); err != nil {
			return nil, fmt.Errorf("count rows in %s: %w", name, err)
		}
		if err := loadSamples(ctx, db, &table); err != nil {
			return nil, fmt.Errorf("read sample rows for %s: %w", name, err)
		}
		tables = append(tables, table)
	}
	return tables, nil
}

func loadSamples(ctx context.Context, db *sql.DB, table *demoTable) error {
	rows, err := db.QueryContext(ctx, "SELECT * FROM "+table.Name+" ORDER BY id DESC LIMIT 5")
	if err != nil {
		return err
	}
	defer rows.Close()
	table.Columns, err = rows.Columns()
	if err != nil {
		return err
	}
	for rows.Next() {
		raw := make([]sql.NullString, len(table.Columns))
		dest := make([]any, len(raw))
		for i := range raw {
			dest[i] = &raw[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		row := make([]string, len(raw))
		for i, value := range raw {
			if value.Valid {
				row[i] = value.String
			} else {
				row[i] = "NULL"
			}
		}
		table.Samples = append(table.Samples, row)
	}
	return rows.Err()
}
