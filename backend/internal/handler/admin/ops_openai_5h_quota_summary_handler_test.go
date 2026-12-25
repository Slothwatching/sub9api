//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubOps5hQuotaAccountRepo struct {
	service.AccountRepository
	allAccounts   []service.Account
	groupAccounts map[int64][]service.Account
}

func (r *stubOps5hQuotaAccountRepo) ListSchedulableByPlatform(_ context.Context, _ string) ([]service.Account, error) {
	return r.allAccounts, nil
}

func (r *stubOps5hQuotaAccountRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, groupID int64, _ string) ([]service.Account, error) {
	return r.groupAccounts[groupID], nil
}

func TestValidateOpsAlertRulePayload_OpenAI5hRemainingWindows(t *testing.T) {
	t.Parallel()

	rawValid := map[string]json.RawMessage{
		"name":        json.RawMessage(`"OpenAI 5h Low"`),
		"metric_type": json.RawMessage(`"openai_5h_remaining_windows"`),
		"operator":    json.RawMessage(`"<"`),
		"threshold":   json.RawMessage(`5.5`),
		"severity":    json.RawMessage(`"P1"`),
	}
	validated, err := validateOpsAlertRulePayload(rawValid)
	require.NoError(t, err)
	require.Equal(t, "openai_5h_remaining_windows", validated.MetricType)
	require.InDelta(t, 5.5, validated.Threshold, 1e-6)
	require.Equal(t, "<", validated.Operator)

	rawNegative := map[string]json.RawMessage{
		"name":        json.RawMessage(`"OpenAI 5h Invalid"`),
		"metric_type": json.RawMessage(`"openai_5h_remaining_windows"`),
		"operator":    json.RawMessage(`"<"`),
		"threshold":   json.RawMessage(`-1`),
	}
	_, err = validateOpsAlertRulePayload(rawNegative)
	require.Error(t, err)
}

func TestOpsHandlerGetDashboardOpenAI5hQuotaSummary(t *testing.T) {
	gin.SetMode(gin.TestMode)

	resetAt := time.Now().UTC().Add(45 * time.Minute).Truncate(time.Second)
	repo := &stubOps5hQuotaAccountRepo{
		groupAccounts: map[int64][]service.Account{
			12: {
				{
					ID:          101,
					Platform:    service.PlatformOpenAI,
					Type:        service.AccountTypeOAuth,
					Status:      service.StatusActive,
					Schedulable: true,
					Extra: map[string]any{
						"codex_5h_used_percent": 25.0,
						"codex_5h_reset_at":     resetAt.Format(time.RFC3339),
					},
				},
			},
		},
	}

	opsSvc := service.NewOpsService(nil, nil, nil, repo, nil, nil, nil, nil, nil, nil, nil)
	handler := NewOpsHandler(opsSvc)

	router := gin.New()
	router.GET("/api/v1/admin/ops/dashboard/openai-5h-quota-summary", handler.GetDashboardOpenAI5hQuotaSummary)

	t.Run("valid group query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/dashboard/openai-5h-quota-summary?platform=openai&group_id=12", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)

		var envelope struct {
			Code int                             `json:"code"`
			Data service.OpsOpenAI5hQuotaSummary `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
		require.Equal(t, 0, envelope.Code)
		require.Equal(t, 1, envelope.Data.SchedulableAccounts)
		require.Equal(t, 1, envelope.Data.CollectedAccounts)
		require.Equal(t, 0, envelope.Data.UncollectedAccounts)
		require.InDelta(t, 0.75, envelope.Data.Remaining5hWindows, 1e-6)
		require.InDelta(t, 75.0, envelope.Data.Avg5hRemainingPercent, 1e-6)
		require.NotNil(t, envelope.Data.Nearest5hResetAt)
		require.Equal(t, resetAt, *envelope.Data.Nearest5hResetAt)
	})

	t.Run("invalid group_id returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/dashboard/openai-5h-quota-summary?group_id=abc", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
}
