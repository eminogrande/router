package proxy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/flags"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/translate"
)

func guidanceEnvelope(t *testing.T) *translate.RequestEnvelope {
	t.Helper()
	env, err := translate.ParseOpenAI([]byte(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	assert.NoError(t, err)
	return env
}

func guidanceOverrideCtx(keys ...flags.Key) context.Context {
	bools := map[flags.Key]bool{
		flags.KeyReplyGuidanceActionFirst:    false,
		flags.KeyReplyGuidanceTerse:          false,
		flags.KeyReplyGuidanceMinimalChanges: false,
	}
	for _, key := range keys {
		bools[key] = true
	}
	return flags.WithOverrides(context.Background(), flags.Overrides{Bools: bools})
}

// The deployment reads ROUTER_REPLY_GUIDANCE_* once at start-up and publishes the
// result through the ingress formats. Without that default the flags never turn
// on, because an unset override is indistinguishable from an explicit false.
func TestReplyGuidance_DeploymentDefaultActivatesTheFragments(t *testing.T) {
	env := guidanceEnvelope(t)

	t.Run("baseline off stays off", func(t *testing.T) {
		formats := ingress.New(0)
		assert.Empty(t, replyGuidance(context.Background(), formats, env, "auto", turntype.MainLoop))
	})

	t.Run("deployment default on activates without an org override", func(t *testing.T) {
		formats := ingress.New(0)
		formats.ReplyGuidanceActionFirst = true
		fragments := replyGuidance(context.Background(), formats, env, "auto", turntype.MainLoop)
		assert.Equal(t, []string{translate.ReplyGuidanceActionFirst}, fragments)
	})

	t.Run("an explicit false override wins over the deployment default", func(t *testing.T) {
		formats := ingress.New(0)
		formats.ReplyGuidanceActionFirst = true
		ctx := flags.WithOverrides(context.Background(), flags.Overrides{
			Bools: map[flags.Key]bool{flags.KeyReplyGuidanceActionFirst: false},
		})
		assert.Empty(t, replyGuidance(ctx, formats, env, "auto", turntype.MainLoop))
	})

	t.Run("an explicit true override activates over the off default", func(t *testing.T) {
		formats := ingress.New(0)
		fragments := replyGuidance(guidanceOverrideCtx(flags.KeyReplyGuidanceTerse), formats, env, "auto", turntype.MainLoop)
		assert.Equal(t, []string{translate.ReplyGuidanceTerse}, fragments)
	})

	t.Run("every fragment follows its own deployment default", func(t *testing.T) {
		formats := ingress.New(0)
		formats.ReplyGuidanceTerse = true
		formats.ReplyGuidanceMinimalChanges = true
		fragments := replyGuidance(context.Background(), formats, env, "auto", turntype.MainLoop)
		assert.Equal(t, []string{translate.ReplyGuidanceTerse, translate.ReplyGuidanceMinimalChanges}, fragments)
	})
}

// A native Responses request can carry a strict structured output that the chat
// conversion drops. The guidance must not leak into the native instructions.
func TestReplyGuidance_NativeStructuredOutputIsNotGuided(t *testing.T) {
	env := guidanceEnvelope(t)
	ctx := guidanceOverrideCtx(flags.KeyReplyGuidanceActionFirst, flags.KeyReplyGuidanceTerse, flags.KeyReplyGuidanceMinimalChanges)
	formats := ingress.New(0)

	t.Run("plain text is guided", func(t *testing.T) {
		assert.NotEmpty(t, replyGuidance(ctx, formats, env, "auto", turntype.MainLoop))
	})

	t.Run("a structured output requirement suppresses guidance", func(t *testing.T) {
		structured := context.WithValue(ctx, responsesRequirementsContextKey{}, router.TranslationRequirements{
			SourceFormat:     router.WireFormatOpenAI,
			Endpoint:         router.EndpointOpenAIResponses,
			StructuredOutput: true,
		})
		assert.Empty(t, replyGuidance(structured, formats, env, "auto", turntype.MainLoop))
	})
}
