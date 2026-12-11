package database

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"gorm.io/gorm/logger"
)

// slowQueryThreshold is the duration above which a query is logged.
const slowQueryThreshold = 250 * time.Millisecond

// queryLogger sends gorm's logs to slog, so they share the server's
// format. It logs SQL without parameter values, so password hashes,
// token hashes and emails never reach the log. Errors callers handle
// themselves (not found, unique violations) aren't logged.
type queryLogger struct {
	level logger.LogLevel
	slow  time.Duration
}

func newQueryLogger() queryLogger {
	return queryLogger{level: logger.Warn, slow: slowQueryThreshold}
}

func (l queryLogger) LogMode(level logger.LogLevel) logger.Interface {
	l.level = level
	return l
}

func (l queryLogger) Info(ctx context.Context, msg string, args ...any) {
	if l.level >= logger.Info {
		slog.InfoContext(ctx, fmt.Sprintf(msg, args...))
	}
}

func (l queryLogger) Warn(ctx context.Context, msg string, args ...any) {
	if l.level >= logger.Warn {
		slog.WarnContext(ctx, fmt.Sprintf(msg, args...))
	}
}

func (l queryLogger) Error(ctx context.Context, msg string, args ...any) {
	if l.level >= logger.Error {
		slog.ErrorContext(ctx, fmt.Sprintf(msg, args...))
	}
}

func (l queryLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	if l.level <= logger.Silent {
		return
	}
	elapsed := time.Since(begin)
	attrs := func() []any {
		sql, rows := fc()
		return []any{"duration_ms", float64(elapsed.Microseconds()) / 1000, "rows", rows, "sql", sql}
	}

	switch {
	case err != nil && l.level >= logger.Error && !IsNotFoundError(err) && !IsUniqueViolation(err, ""):
		slog.ErrorContext(ctx, "database query failed", append([]any{"err", err}, attrs()...)...)
	case l.slow > 0 && elapsed > l.slow && l.level >= logger.Warn:
		slog.WarnContext(ctx, "slow database query", attrs()...)
	case l.level >= logger.Info:
		slog.DebugContext(ctx, "database query", attrs()...)
	}
}

// ParamsFilter implements gorm's logger.ParamsFilter: logged SQL keeps
// its $n placeholders instead of the values.
func (l queryLogger) ParamsFilter(_ context.Context, sql string, _ ...any) (string, []any) {
	return sql, nil
}
