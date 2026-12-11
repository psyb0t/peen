//go:build integration

package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/psyb0t/peen/tests/testinfra"
	"github.com/stretchr/testify/require"
)

func TestAPITelegramOffIgnoresUnusedBotConfiguration(t *testing.T) {
	variant := startAPIVariant(t, testinfra.VariantOptions{
		Environment: map[string]string{
			"PEEN_TELEGRAM":           "false",
			"PEEN_TELEGRAM_TOKEN":     "EXAMPLE-DO-NOT-USE",
			"PEEN_TELEGRAM_WORKSPACE": "relative",
		},
	})
	response := variantRequest(t, variant, http.MethodGet,
		"/api/v1/cron/jobs", nil)
	requireVariantStatus(t, variant, response, http.StatusOK)
}

// With the bot on, the controller accepts the bot's configuration, starts its
// polling service and stays ready. A real exchange with the Bot API needs a
// mock of it, which the controller cannot reach while the API address is a
// constant.
func TestAPITelegramOnStartsThePollingService(t *testing.T) {
	variant := startAPIVariant(t, testinfra.VariantOptions{
		Environment: map[string]string{
			"PEEN_TELEGRAM":               "true",
			"PEEN_TELEGRAM_TOKEN":         "1:EXAMPLE-DO-NOT-USE",
			"PEEN_TELEGRAM_ALLOWED_CHATS": "1",
			"PEEN_TELEGRAM_WORKSPACE":     testinfra.ContainerWorkingDirectory,
		},
	})

	eventually(t, func() bool {
		logs, err := variant.AppLogs(t.Context())
		require.NoError(t, err)

		return strings.Contains(logs, "Telegram polling started")
	}, requestTimeout, time.Second, "the Telegram service never started")
}
