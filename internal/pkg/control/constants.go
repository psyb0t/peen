package control

import "time"

const (
	feedSubscriberBuffer       = 8
	feedPumpRetryDelay         = 500 * time.Millisecond
	feedPumpMaxRetries         = 5
	conversationCleanupTimeout = 10 * time.Second
	workspaceFileMode          = 0o640
	workspaceDirectoryMode     = 0o750
)

// Service names for the two control services. They live here rather than in
// either service because the dependency edge between them needs the other's
// name, and a service never imports a sibling service.
const (
	// CoreServiceName opens configuration, SQLite, the provider registry, the
	// workspace policy, and the agent runtime.
	CoreServiceName = "control-core"

	// APIServiceName serves REST, the global WebSocket feed, and metrics over
	// what CoreServiceName opened.
	APIServiceName      = "control-api"
	CronServiceName     = "control-cron"
	TelegramServiceName = "control-telegram"
)
