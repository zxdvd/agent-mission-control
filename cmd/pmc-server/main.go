package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/observer"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

var version = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		slog.Error("pmc-server", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "preferences" {
		return managePreferences(args[1:], os.Stdin, os.Stdout)
	}
	if len(args) > 0 && args[0] == "backup" {
		return backup(ctx, args[1:])
	}
	flags := flag.NewFlagSet("pmc-server", flag.ContinueOnError)
	listen := flags.String("listen", envOr("PMC_LISTEN", "127.0.0.1:8080"), "HTTP listen address")
	database := flags.String("db", defaultDatabase(), "SQLite database path")
	webDir := flags.String("web-dir", os.Getenv("PMC_WEB_DIR"), "compiled web directory (default: web/dist when present)")
	prefDir := flags.String("expression-preferences-dir", "", "protected host directory for read-only Work reply preferences")
	resume := flags.Bool("resume-runtime", false, "enable normal scheduling after verifying a restored backup")
	showVersion := flags.Bool("version", false, "print the server build version")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: pmc-server [options]")
		fmt.Fprintln(flags.Output(), "       pmc-server backup --db FILE --output FILE")
		fmt.Fprintln(flags.Output(), "       pmc-server preferences show|set|clear|check --dir DIR --db FILE [--expect REV]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	site, err := openWeb(*webDir)
	if err != nil {
		return err
	}
	return serve(ctx, *listen, *database, *resume, site, *prefDir)
}

func backup(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("pmc-server backup", flag.ContinueOnError)
	database := flags.String("db", defaultDatabase(), "SQLite database path")
	output := flags.String("output", "", "path to a new backup file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if err := platform.Backup(ctx, *database, *output); err != nil {
		return err
	}
	slog.Info("backup completed", "output", *output)
	return nil
}

func serve(ctx context.Context, listen, database string, resume bool, site *webUI, prefDir string) error {
	token := os.Getenv("PMC_API_TOKEN")
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listen, err)
	}
	defer listener.Close()
	address := listener.Addr().(*net.TCPAddr)
	if !address.IP.IsLoopback() && token == "" {
		return errors.New("PMC_API_TOKEN is required when listening outside loopback")
	}
	path, release, err := platform.LockDatabase(database)
	if err != nil {
		return err
	}
	defer release()
	db, err := platform.Open(path, ledger.Migration, mission.Migration, execution.Migration, observer.Migration,
		execution.ScheduleReceiptsMigration, execution.ConcurrencyMigration, feishu.Migration, mission.ProjectDefaultCWDMigration,
		execution.ProjectDispatchMigration, execution.ModelPolicyMigration, managerchat.Migration, managerchat.UnreadMigration,
		managerchat.ProjectReceiptMigration, managerchat.DomainReceiptMigration, webSessionMigration, feishu.DigestMigration,
		mission.ProjectFollowupMigration, execution.RetiredObservationMigration, feishu.PrivateChatMigration,
		platform.WorkIdentifierMigration, feishu.PrivateWorkerProfileMigration, execution.GitLabMergeWaitMigration,
		execution.GitLabMergeWaitRevisionMigration, execution.GerritMergeWaitMigration, mission.ProjectWorkGroupsMigration,
		managerchat.DetailWorkMigration, execution.NativeReceiptMigration, feishu.DigestSourcesMigration, managerchat.DisplayReplyMigration, feishu.WorkQuestionDigestMigration, feishu.WorkerDigestMigration, managerchat.ACPMigration,
		managerchat.ProjectManagerFailureMigration, managerchat.ProjectManagerFailureReaderMigration, feishu.OriginReplyMigration, managerchat.WorkResultMigration, managerchat.OriginReviewMigration, managerchat.WorkResultStageMigration, feishu.WorkResultDigestMigration, managerchat.IndependentWorkMigration, feishu.IndependentDigestMigration, managerchat.DeferredStagesMigration, feishu.DeferredDeliveryMigration, managerchat.StageCompletionMigration, managerchat.SummaryStageCompletionMigration, mission.GroupPlanMigration, feishu.GroupPlanDigestMigration, feishu.WebOriginDigestMigration, feishu.LegacyInputOriginMigration, execution.ProjectDelegationMigration, managerchat.ReplyRefsMigration, managerchat.AssignmentReturnMigration, managerchat.AssignmentFailureMigration)
	if err != nil {
		return err
	}
	defer db.Close()

	restorePending, err := platform.RestorePending(ctx, db)
	if err != nil {
		return err
	}
	if restorePending && resume {
		if err := platform.ConfirmRestore(ctx, db); err != nil {
			return err
		}
		restorePending = false
	}
	if restorePending {
		if err := os.Setenv("PMC_RUNTIME_DISABLED", "1"); err != nil {
			return err
		}
		slog.Warn("runtime held for backup reconciliation")
	}
	if err := initLocalEnv(address, path); err != nil {
		return err
	}

	preferences, err := loadIntegrationPreferences(path)
	if err != nil {
		return err
	}
	if err := preferences.scm.Apply(ctx, db); err != nil {
		return err
	}
	// Clear the inherited secret after capturing the startup configuration and
	// before any observer or agent subprocess starts.
	var transport feishu.Transport
	var feishuConfigErr error
	if !restorePending {
		wire, err := preferences.feishu.Transport()
		if err != nil {
			feishuConfigErr = err
			slog.Warn("Feishu integration unavailable", "error", err)
		} else if wire != nil {
			transport = wire
		}
	}
	if err := os.Unsetenv("PMC_FEISHU_APP_SECRET"); err != nil {
		return err
	}
	bridge := feishu.New(db, transport)
	projectDrafts := !restorePending && os.Getenv("PMC_RUNTIME_DISABLED") != "1"
	chat := managerchat.New(db, managerchat.Config{
		GlobalACP:             true,
		ProjectDrafts:         projectDrafts,
		PrivateReplies:        bridge,
		ExpressionPreferences: replyPreferences(prefDir, path),
		Reasoner:              managerchat.NewNativeReasoner(db), ResolveFocus: managerchat.ResolveFocus,
		LoadFacts: managerchat.WithRunReplyFacts(feishu.OriginalRunReplies), ApplyAction: managerchat.ApplyAction, Hold: restorePending,
	})
	bridge.SetAcknowledgment(os.Getenv("PMC_FEISHU_ACK_EMOJI"))
	if feishuConfigErr != nil {
		bridge.SetConfigError(feishuConfigErr)
	}
	workerCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	backend := router(db, restorePending, bridge, preferences, chat)
	workers := []<-chan struct{}{execution.Start(workerCtx, db, observer.WatchesGerritChange), observer.Start(workerCtx, db), bridge.Start(workerCtx), chat.Start(workerCtx)}
	if projectDrafts {
		workers = append(workers, managerchat.StartProjectFollowup(workerCtx, db))
	}
	server := &http.Server{
		Handler:           serverHandler(backend, site, token, db),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	slog.Info("server listening", "address", address.String(), "database", path, "version", version)
	listening := make(chan error, 1)
	go func() { listening <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
	case err = <-listening:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	stopWorkers()
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if stopErr := server.Shutdown(shutdown); stopErr != nil {
		err = errors.Join(err, stopErr, server.Close())
	}
	for _, done := range workers {
		select {
		case <-done:
		case <-shutdown.Done():
			return errors.Join(err, shutdown.Err())
		}
	}
	return err
}

func initLocalEnv(addr *net.TCPAddr, path string) error {
	if os.Getenv("PMC_DATA_DIR") == "" {
		if err := os.Setenv("PMC_DATA_DIR", filepath.Dir(path)); err != nil {
			return err
		}
	}
	if os.Getenv("PMC_SERVER") != "" {
		return nil
	}
	host := addr.IP.String()
	if addr.IP.IsUnspecified() {
		host = "127.0.0.1"
		if addr.IP.To4() == nil {
			host = "::1"
		}
	}
	return os.Setenv("PMC_SERVER", "http://"+net.JoinHostPort(host, strconv.Itoa(addr.Port)))
}

func defaultDatabase() string {
	if path := os.Getenv("PMC_DB"); path != "" {
		return path
	}
	if dir := os.Getenv("PMC_DATA_DIR"); dir != "" {
		return filepath.Join(dir, "pmc.db")
	}
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
		return filepath.Join(dir, "pmc", "pmc.db")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "share", "pmc", "pmc.db")
	}
	return filepath.Join(".pmc", "pmc.db")
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
