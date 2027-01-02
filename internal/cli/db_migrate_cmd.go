package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/spf13/cobra"
)

const (
	dbDefaultComponents                = "blob,collab,search"
	dbAPICodeSchemaVersionAhead        = "SCHEMA_VERSION_AHEAD"
	dbAPICodeMigrationChecksumMismatch = "MIGRATION_CHECKSUM_MISMATCH"
)

type dbOptions struct {
	Store       string
	StateDir    string
	SearchDB    string
	PostgresDSN string
	Components  []dbmigrate.Component
	JSON        bool
	DryRun      bool
}

type dbComponentStatus struct {
	Component       string `json:"component"`
	Initialized     bool   `json:"initialized"`
	CurrentVersion  int    `json:"current_version"`
	TargetVersion   int    `json:"target_version"`
	PendingVersions []int  `json:"pending_versions"`
	AheadOfBinary   bool   `json:"ahead_of_binary"`
}

type dbStatusOutput struct {
	Store      string              `json:"store"`
	StateDir   string              `json:"state_dir,omitempty"`
	Components []dbComponentStatus `json:"components"`
}

type dbComponentMigration struct {
	Component       string `json:"component"`
	PreviousVersion int    `json:"previous_version"`
	CurrentVersion  int    `json:"current_version"`
	TargetVersion   int    `json:"target_version"`
	AppliedVersions []int  `json:"applied_versions"`
	PendingVersions []int  `json:"pending_versions"`
	Upgraded        bool   `json:"upgraded"`
	DryRun          bool   `json:"dry_run"`
}

type dbMigrateOutput struct {
	Store      string                 `json:"store"`
	StateDir   string                 `json:"state_dir,omitempty"`
	DryRun     bool                   `json:"dry_run"`
	Upgraded   bool                   `json:"upgraded"`
	Components []dbComponentMigration `json:"components"`
}

func newDBCmd(rt *Runtime) *cobra.Command {
	_ = rt
	cmd := newGroupCommand("db", "Inspect and migrate database schemas without starting the server")
	cmd.PersistentPreRunE = func(*cobra.Command, []string) error { return nil }
	registerDBFlags(cmd)
	cmd.AddCommand(newDBMigrateCmd(), newDBStatusCmd())
	return cmd
}

func registerDBFlags(cmd *cobra.Command) {
	flags := cmd.PersistentFlags()
	flags.String("store", serverDefaultStore, "database store backend: sqlite or postgresql (env ERYA_STORE)")
	flags.String("search-db", "", "SQLite search database path (env ERYA_SEARCH_DB)")
	flags.String("postgres-dsn", "", "PostgreSQL connection string (env ERYA_POSTGRES_DSN)")
	flags.String("components", dbDefaultComponents, "comma-separated components: blob,collab,search")
}

func newDBMigrateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Initialize or upgrade database schemas without starting the server",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dryRun, err := getBoolFlag(cmd, "dry-run")
			if err != nil {
				return usageError("invalid --dry-run value")
			}
			opts, err := resolveDBOptions(cmd, os.Getenv, dryRun)
			if err != nil {
				return err
			}
			output, err := runDBMigrate(cmd.Context(), opts)
			if err != nil {
				return err
			}
			return writeDBMigrateOutput(cmd.OutOrStdout(), opts, output)
		},
	}
	cmd.Flags().Bool("dry-run", false, "report pending migrations without modifying any database")
	return cmd
}

func newDBStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Inspect database schema migration status without starting the server",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts, err := resolveDBOptions(cmd, os.Getenv, false)
			if err != nil {
				return err
			}
			output, err := runDBStatus(cmd.Context(), opts)
			if err != nil {
				return err
			}
			return writeDBStatusOutput(cmd.OutOrStdout(), opts, output)
		},
	}
}

func resolveDBOptions(cmd *cobra.Command, envLookup func(string) string, dryRun bool) (dbOptions, error) {
	store := strings.ToLower(strings.TrimSpace(
		resolveString(cmd, envLookup, "store", envServerStore, serverDefaultStore),
	))
	stateDir := strings.TrimSpace(resolveString(cmd, envLookup, "state-dir", envServerStateDir, serverDefaultStateDir))
	searchDB := strings.TrimSpace(resolveString(cmd, envLookup, "search-db", envServerSearchDB, ""))
	postgresDSN := resolveString(cmd, envLookup, "postgres-dsn", envServerPostgresDSN, "")
	rawComponents := dbDefaultComponents
	if flagChanged(cmd, "components") {
		rawComponents = getStringFlag(cmd, "components")
	}
	components, err := parseDBComponents(rawComponents)
	if err != nil {
		return dbOptions{}, err
	}
	jsonOutput, err := resolveBoolFlag(cmd, envLookup)
	if err != nil {
		return dbOptions{}, err
	}
	if stateDir == "" {
		return dbOptions{}, usageError("state-dir must not be empty")
	}
	switch store {
	case serverDefaultStore:
	case serverStorePostgres:
		if strings.TrimSpace(postgresDSN) == "" {
			return dbOptions{}, usageError("postgres-dsn is required when store is postgresql")
		}
		if searchDB != "" {
			return dbOptions{}, usageError("search-db cannot be combined with --store postgresql")
		}
	default:
		return dbOptions{}, usageError("store must be sqlite or postgresql")
	}
	return dbOptions{
		Store:       store,
		StateDir:    stateDir,
		SearchDB:    searchDB,
		PostgresDSN: postgresDSN,
		Components:  components,
		JSON:        jsonOutput,
		DryRun:      dryRun,
	}, nil
}

func parseDBComponents(raw string) ([]dbmigrate.Component, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, usageError("components must not be empty")
	}
	selected := make(map[dbmigrate.Component]struct{}, 3)
	for _, token := range strings.Split(trimmed, ",") {
		name := strings.ToLower(strings.TrimSpace(token))
		if name == "" {
			return nil, usageError("invalid --components value %q", raw)
		}
		component := dbmigrate.Component(name)
		switch component {
		case dbmigrate.ComponentBlob, dbmigrate.ComponentCollab, dbmigrate.ComponentSearch:
			selected[component] = struct{}{}
		default:
			return nil, usageError("unknown component %q; allowed components are blob, collab, search", name)
		}
	}
	ordered := make([]dbmigrate.Component, 0, len(selected))
	for _, component := range []dbmigrate.Component{
		dbmigrate.ComponentBlob,
		dbmigrate.ComponentCollab,
		dbmigrate.ComponentSearch,
	} {
		if _, ok := selected[component]; ok {
			ordered = append(ordered, component)
		}
	}
	return ordered, nil
}

func dbMigrationsFor(component dbmigrate.Component) ([]dbmigrate.Migration, error) {
	switch component {
	case dbmigrate.ComponentBlob:
		return blob.Migrations(), nil
	case dbmigrate.ComponentCollab:
		return collab.Migrations(), nil
	case dbmigrate.ComponentSearch:
		return search.Migrations(), nil
	default:
		return nil, usageError("unknown component %q; allowed components are blob, collab, search", component)
	}
}

func runDBStatus(ctx context.Context, opts dbOptions) (dbStatusOutput, error) {
	ctx = ensureDBContext(ctx)
	output := dbStatusOutput{
		Store:      opts.Store,
		Components: make([]dbComponentStatus, 0, len(opts.Components)),
	}
	if opts.Store == serverDefaultStore {
		output.StateDir = opts.StateDir
		for _, component := range opts.Components {
			migrations, err := dbMigrationsFor(component)
			if err != nil {
				return dbStatusOutput{}, err
			}
			status, err := statusSQLiteComponent(ctx, opts, component, migrations)
			if err != nil {
				return dbStatusOutput{}, err
			}
			output.Components = append(output.Components, newDBComponentStatus(status))
		}
		return output, nil
	}
	db, err := pgutil.OpenDB(ctx, opts.PostgresDSN, pgutil.PoolOptions{})
	if err != nil {
		return dbStatusOutput{}, wrapDBGeneralError("open postgres database", err, opts.PostgresDSN)
	}
	defer func() { _ = db.Close() }()
	for _, component := range opts.Components {
		migrations, err := dbMigrationsFor(component)
		if err != nil {
			return dbStatusOutput{}, err
		}
		status, err := dbmigrate.Status(ctx, db, pgutil.DialectPostgres, component, migrations)
		if err != nil {
			return dbStatusOutput{}, wrapDBGeneralError(
				fmt.Sprintf("read status for component %q", component), err, opts.PostgresDSN,
			)
		}
		output.Components = append(output.Components, newDBComponentStatus(status))
	}
	return output, nil
}

func runDBMigrate(ctx context.Context, opts dbOptions) (dbMigrateOutput, error) {
	ctx = ensureDBContext(ctx)
	output := dbMigrateOutput{
		Store:      opts.Store,
		DryRun:     opts.DryRun,
		Components: make([]dbComponentMigration, 0, len(opts.Components)),
	}
	if opts.Store == serverDefaultStore {
		output.StateDir = opts.StateDir
		for _, component := range opts.Components {
			migrations, err := dbMigrationsFor(component)
			if err != nil {
				return dbMigrateOutput{}, err
			}
			report, err := migrateSQLiteComponent(ctx, opts, component, migrations)
			if err != nil {
				return dbMigrateOutput{}, err
			}
			output.Upgraded = output.Upgraded || report.Upgraded
			output.Components = append(output.Components, newDBComponentMigration(report))
		}
		return output, nil
	}
	db, err := pgutil.OpenDB(ctx, opts.PostgresDSN, pgutil.PoolOptions{})
	if err != nil {
		return dbMigrateOutput{}, wrapDBGeneralError("open postgres database", err, opts.PostgresDSN)
	}
	defer func() { _ = db.Close() }()
	for _, component := range opts.Components {
		migrations, err := dbMigrationsFor(component)
		if err != nil {
			return dbMigrateOutput{}, err
		}
		report, err := dbmigrate.Migrate(
			ctx, db, pgutil.DialectPostgres, component, migrations,
			dbmigrate.MigrateOptions{DryRun: opts.DryRun},
		)
		if err != nil {
			return dbMigrateOutput{}, wrapDBMigrationError(
				fmt.Sprintf("migrate component %q", component), err, opts.PostgresDSN,
			)
		}
		output.Upgraded = output.Upgraded || report.Upgraded
		output.Components = append(output.Components, newDBComponentMigration(report))
	}
	return output, nil
}

func statusSQLiteComponent(
	ctx context.Context,
	opts dbOptions,
	component dbmigrate.Component,
	migrations []dbmigrate.Migration,
) (dbmigrate.MigrationStatus, error) {
	dbPath := dbSQLitePath(opts, component)
	exists, err := sqliteFileExists(dbPath)
	if err != nil {
		return dbmigrate.MigrationStatus{}, wrapDBGeneralError(
			fmt.Sprintf("inspect sqlite database for component %q", component), err, "",
		)
	}
	if !exists {
		return uninitializedMigrationStatus(component, len(migrations)), nil
	}
	db, err := openSQLiteMigrationDB(ctx, dbPath)
	if err != nil {
		return dbmigrate.MigrationStatus{}, wrapDBGeneralError(
			fmt.Sprintf("open sqlite database for component %q", component), err, "",
		)
	}
	defer func() { _ = db.Close() }()
	status, err := dbmigrate.Status(ctx, db, pgutil.DialectSQLite, component, migrations)
	if err != nil {
		return dbmigrate.MigrationStatus{}, wrapDBGeneralError(
			fmt.Sprintf("read status for component %q", component), err, "",
		)
	}
	return status, nil
}

func migrateSQLiteComponent(
	ctx context.Context,
	opts dbOptions,
	component dbmigrate.Component,
	migrations []dbmigrate.Migration,
) (dbmigrate.MigrateReport, error) {
	dbPath := dbSQLitePath(opts, component)
	if opts.DryRun {
		exists, err := sqliteFileExists(dbPath)
		if err != nil {
			return dbmigrate.MigrateReport{}, wrapDBGeneralError(
				fmt.Sprintf("inspect sqlite database for component %q", component), err, "",
			)
		}
		if !exists {
			return uninitializedDryRunReport(component, len(migrations)), nil
		}
		db, err := openSQLiteMigrationDB(ctx, dbPath)
		if err != nil {
			return dbmigrate.MigrateReport{}, wrapDBGeneralError(
				fmt.Sprintf("open sqlite database for component %q", component), err, "",
			)
		}
		defer func() { _ = db.Close() }()
		report, err := dbmigrate.Migrate(
			ctx, db, pgutil.DialectSQLite, component, migrations,
			dbmigrate.MigrateOptions{DryRun: true},
		)
		if err != nil {
			return dbmigrate.MigrateReport{}, wrapDBMigrationError(
				fmt.Sprintf("migrate component %q", component), err, "",
			)
		}
		return report, nil
	}

	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		return dbmigrate.MigrateReport{}, wrapDBGeneralError(
			fmt.Sprintf("create sqlite database directory for component %q", component), err, "",
		)
	}
	if component == dbmigrate.ComponentBlob {
		if err := prepareSQLiteBlobFile(dbPath); err != nil {
			return dbmigrate.MigrateReport{}, wrapDBGeneralError(
				fmt.Sprintf("prepare sqlite database for component %q", component), err, "",
			)
		}
	}
	db, err := openSQLiteMigrationDB(ctx, dbPath)
	if err != nil {
		return dbmigrate.MigrateReport{}, wrapDBGeneralError(
			fmt.Sprintf("open sqlite database for component %q", component), err, "",
		)
	}
	defer func() { _ = db.Close() }()
	report, err := dbmigrate.Migrate(
		ctx, db, pgutil.DialectSQLite, component, migrations, dbmigrate.MigrateOptions{},
	)
	if err != nil {
		return dbmigrate.MigrateReport{}, wrapDBMigrationError(
			fmt.Sprintf("migrate component %q", component), err, "",
		)
	}
	return report, nil
}

func dbSQLitePath(opts dbOptions, component dbmigrate.Component) string {
	switch component {
	case dbmigrate.ComponentBlob:
		return filepath.Join(opts.StateDir, "blobmeta.sqlite")
	case dbmigrate.ComponentCollab:
		return filepath.Join(opts.StateDir, "collab.sqlite")
	case dbmigrate.ComponentSearch:
		if opts.SearchDB != "" {
			return opts.SearchDB
		}
		return filepath.Join(opts.StateDir, "search.sqlite")
	default:
		return filepath.Join(opts.StateDir, string(component)+".sqlite")
	}
}

func sqliteFileExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if err == nil {
		if info.IsDir() {
			return false, fmt.Errorf("sqlite database path %q is a directory", path)
		}
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func openSQLiteMigrationDB(ctx context.Context, dbPath string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout = 5000`); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func prepareSQLiteBlobFile(path string) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return fmt.Errorf("metadata path %q is not a regular file", path)
		}
		if info.Mode().Perm() != 0o600 {
			return os.Chmod(path, 0o600)
		}
		return nil
	case errors.Is(err, fs.ErrNotExist):
		file, openErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // metadata file created with owner-only permissions
		if openErr != nil {
			return openErr
		}
		if chmodErr := file.Chmod(0o600); chmodErr != nil {
			_ = file.Close()
			return chmodErr
		}
		return file.Close()
	default:
		return err
	}
}

func pendingVersionsAfter(currentVersion, targetVersion int) []int {
	pending := make([]int, 0)
	for version := currentVersion + 1; version <= targetVersion; version++ {
		pending = append(pending, version)
	}
	return pending
}

func uninitializedMigrationStatus(component dbmigrate.Component, targetVersion int) dbmigrate.MigrationStatus {
	return dbmigrate.MigrationStatus{
		Component:       component,
		Initialized:     false,
		CurrentVersion:  0,
		TargetVersion:   targetVersion,
		PendingVersions: pendingVersionsAfter(0, targetVersion),
		AheadOfBinary:   false,
	}
}

func uninitializedDryRunReport(component dbmigrate.Component, targetVersion int) dbmigrate.MigrateReport {
	return dbmigrate.MigrateReport{
		Component:       component,
		PreviousVersion: 0,
		CurrentVersion:  0,
		TargetVersion:   targetVersion,
		AppliedVersions: make([]int, 0),
		PendingVersions: pendingVersionsAfter(0, targetVersion),
		Upgraded:        false,
		DryRun:          true,
	}
}

func newDBComponentStatus(status dbmigrate.MigrationStatus) dbComponentStatus {
	pending := status.PendingVersions
	if pending == nil {
		pending = make([]int, 0)
	}
	return dbComponentStatus{
		Component:       string(status.Component),
		Initialized:     status.Initialized,
		CurrentVersion:  status.CurrentVersion,
		TargetVersion:   status.TargetVersion,
		PendingVersions: pending,
		AheadOfBinary:   status.AheadOfBinary,
	}
}

func newDBComponentMigration(report dbmigrate.MigrateReport) dbComponentMigration {
	applied := report.AppliedVersions
	if applied == nil {
		applied = make([]int, 0)
	}
	pending := report.PendingVersions
	if pending == nil {
		pending = make([]int, 0)
	}
	return dbComponentMigration{
		Component:       string(report.Component),
		PreviousVersion: report.PreviousVersion,
		CurrentVersion:  report.CurrentVersion,
		TargetVersion:   report.TargetVersion,
		AppliedVersions: applied,
		PendingVersions: pending,
		Upgraded:        report.Upgraded,
		DryRun:          report.DryRun,
	}
}

func writeDBStatusOutput(w io.Writer, opts dbOptions, output dbStatusOutput) error {
	if opts.JSON {
		if err := WriteJSON(w, output); err != nil {
			return wrapDBGeneralError("write db status output", err, "")
		}
		return nil
	}
	rows := make([][]string, 0, len(output.Components))
	for _, component := range output.Components {
		rows = append(rows, []string{
			component.Component,
			strconv.FormatBool(component.Initialized),
			strconv.Itoa(component.CurrentVersion),
			strconv.Itoa(component.TargetVersion),
			formatDBVersionList(component.PendingVersions),
			strconv.FormatBool(component.AheadOfBinary),
		})
	}
	if err := WriteTable(
		w,
		[]string{"COMPONENT", "INITIALIZED", "CURRENT", "TARGET", "PENDING", "AHEAD"},
		rows,
	); err != nil {
		return wrapDBGeneralError("write db status output", err, "")
	}
	return nil
}

func writeDBMigrateOutput(w io.Writer, opts dbOptions, output dbMigrateOutput) error {
	if opts.JSON {
		if err := WriteJSON(w, output); err != nil {
			return wrapDBGeneralError("write db migrate output", err, "")
		}
		return nil
	}
	rows := make([][]string, 0, len(output.Components))
	for _, component := range output.Components {
		rows = append(rows, []string{
			component.Component,
			strconv.Itoa(component.PreviousVersion),
			strconv.Itoa(component.CurrentVersion),
			strconv.Itoa(component.TargetVersion),
			formatDBVersionList(component.AppliedVersions),
			formatDBVersionList(component.PendingVersions),
			strconv.FormatBool(component.Upgraded),
			strconv.FormatBool(component.DryRun),
		})
	}
	if err := WriteTable(
		w,
		[]string{"COMPONENT", "PREVIOUS", "CURRENT", "TARGET", "APPLIED", "PENDING", "UPGRADED", "DRY_RUN"},
		rows,
	); err != nil {
		return wrapDBGeneralError("write db migrate output", err, "")
	}
	return nil
}

func formatDBVersionList(versions []int) string {
	if len(versions) == 0 {
		return "-"
	}
	parts := make([]string, len(versions))
	for i, version := range versions {
		parts[i] = strconv.Itoa(version)
	}
	return strings.Join(parts, ",")
}

func wrapDBMigrationError(operation string, err error, dsn string) error {
	return newDBCommandError(operation, err, dsn, true)
}

func wrapDBGeneralError(operation string, err error, dsn string) error {
	return newDBCommandError(operation, err, dsn, false)
}

func newDBCommandError(operation string, err error, dsn string, classifyMigration bool) error {
	if err == nil {
		return &CLIError{Code: ExitGeneral, Message: operation}
	}
	safeErr := pgutil.SanitizeError(err, dsn)
	if safeErr == nil {
		safeErr = err
	}
	message := operation
	if safeErr.Error() != "" {
		message = fmt.Sprintf("%s: %s", operation, safeErr.Error())
	}
	cliErr := &CLIError{Code: ExitGeneral, Message: message, Cause: safeErr}
	if classifyMigration {
		switch {
		case errors.Is(err, dbmigrate.ErrSchemaVersionAhead):
			cliErr.APICode = dbAPICodeSchemaVersionAhead
		case errors.Is(err, dbmigrate.ErrMigrationChecksumMismatch):
			cliErr.APICode = dbAPICodeMigrationChecksumMismatch
		}
	}
	return cliErr
}

func ensureDBContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
