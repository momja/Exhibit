package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIConnectorInteractionIsSecretFreeAndRevisionChecked(t *testing.T) {
	s, input := newQuestionSession(t)
	s.expireInteractions("")
	id := uuid.NewString()
	payload, _ := json.Marshal(map[string]string{"toolCallId": "tool-api", "proposalId": id})
	line, _ := json.Marshal(map[string]string{"type": "extension_ui_request", "method": "input", "id": "api-1", "title": apiConnectorDialogTitle, "placeholder": string(payload)})
	s.handleLine(line)
	called := 0
	resolve := func(ctx context.Context, current Interaction) (InteractionCompletion, error) {
		called++
		assert.Equal(t, id, current.ProposalID)
		return APIConnectorCompletion("approved")
	}
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "api-1", 0, InteractionAPIConnector, resolve), ErrInvalidInteractionAction)
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "api-1", 2, InteractionAPIConnector, resolve), ErrInteractionStale)
	require.ErrorIs(t, s.RespondQuestions(context.Background(), "api-1", QuestionAction{Revision: 1, Action: "answer"}), ErrInvalidInteractionAction)
	assert.Zero(t, called)
	require.Error(t, s.ResolveInteraction(context.Background(), "api-1", 1, InteractionAPIConnector, func(context.Context, Interaction) (InteractionCompletion, error) {
		return InteractionCompletion{}, errors.New("quota unavailable")
	}))
	interaction, _ := s.Interaction("api-1")
	assert.True(t, interaction.Pending())
	input.fail = true
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "api-1", 1, InteractionAPIConnector, resolve), ErrInteractionDeliveryPending)
	interaction, _ = s.Interaction("api-1")
	assert.True(t, interaction.Pending())
	assert.True(t, interaction.DeliveryPending)
	assert.EqualValues(t, 2, interaction.Revision)
	input.fail = false
	// A new approval cannot repeat the effect while delivery is pending.
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "api-1", 2, InteractionAPIConnector, resolve), ErrInteractionDeliveryPending)
	require.NoError(t, s.RedeliverInteraction(context.Background(), "api-1", 2, InteractionAPIConnector, resolve))
	require.ErrorIs(t, s.ResolveInteraction(context.Background(), "api-1", 1, InteractionAPIConnector, resolve), ErrInteractionExpired)
	assert.Equal(t, 2, called)
	assert.Contains(t, input.String(), `\"status\":\"approved\"`)
	assert.NotContains(t, input.String(), id, "only outcome reaches subprocess")
	interaction, _ = s.Interaction("api-1")
	assert.Equal(t, InteractionCompleted, interaction.State)
}

func TestAPIConnectorRedeliveryReconcilesRemovedConnection(t *testing.T) {
	s, input := newQuestionSession(t)
	s.expireInteractions("")
	require.True(t, s.addInteraction(Interaction{ID: "connector-retry", Kind: InteractionAPIConnector, ToolCallID: "tool-retry", ProposalID: uuid.NewString(), Blocking: true}))
	ctx := context.Background()
	input.fail = true
	commits := 0
	err := s.ResolveInteraction(ctx, "connector-retry", 1, InteractionAPIConnector, func(context.Context, Interaction) (InteractionCompletion, error) {
		commits++
		return APIConnectorCompletion("approved")
	})
	require.ErrorIs(t, err, ErrInteractionDeliveryPending)
	input.fail = false
	require.NoError(t, s.RedeliverInteraction(ctx, "connector-retry", 2, InteractionAPIConnector, func(context.Context, Interaction) (InteractionCompletion, error) {
		return APIConnectorCompletion("disconnected")
	}))
	assert.Equal(t, 1, commits)
	assert.Contains(t, input.String(), `\"status\":\"disconnected\"`)
	assert.NotContains(t, input.String(), `approved`)
	for _, invalid := range []string{"pending", "", `approved", "secret":"unsafe`} {
		_, err := APIConnectorCompletion(invalid)
		require.ErrorIs(t, err, ErrInvalidInteractionAction)
	}
}
