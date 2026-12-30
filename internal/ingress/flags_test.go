package ingress_test

import (
	"context"
	"testing"

	"weave-os/router/internal/flags"
	"weave-os/router/internal/ingress"

	"github.com/stretchr/testify/assert"
)

func TestCCTaskToolsCrossVendorResolution(t *testing.T) {
	formats := ingress.New(0)
	assert.False(t, formats.TaskToolsCrossVendor(context.Background()),
		"the task-list tools stay stripped until an installation opts in")

	on := flags.WithOverrides(context.Background(), flags.Overrides{
		Bools: map[flags.Key]bool{flags.KeyCCTaskToolsCrossVendor: true},
	})
	assert.True(t, formats.TaskToolsCrossVendor(on))

	deploymentOn := ingress.New(0)
	deploymentOn.CCTaskToolsCrossVendor = true
	assert.True(t, deploymentOn.TaskToolsCrossVendor(context.Background()))
	off := flags.WithOverrides(context.Background(), flags.Overrides{
		Bools: map[flags.Key]bool{flags.KeyCCTaskToolsCrossVendor: false},
	})
	assert.False(t, deploymentOn.TaskToolsCrossVendor(off))
}

func TestReplyGuidanceResolution(t *testing.T) {
	formats := ingress.New(0)
	assert.False(t, formats.ReplyGuidanceActionFirstEnabled(context.Background()),
		"reply guidance stays off until an installation opts in")
	assert.False(t, formats.ReplyGuidanceTerseEnabled(context.Background()))
	assert.False(t, formats.ReplyGuidanceMinimalChangesEnabled(context.Background()))

	on := flags.WithOverrides(context.Background(), flags.Overrides{
		Bools: map[flags.Key]bool{flags.KeyReplyGuidanceActionFirst: true},
	})
	assert.True(t, formats.ReplyGuidanceActionFirstEnabled(on))
	assert.False(t, formats.ReplyGuidanceTerseEnabled(on))

	deploymentOn := ingress.New(0)
	deploymentOn.ReplyGuidanceActionFirst = true
	deploymentOn.ReplyGuidanceTerse = true
	deploymentOn.ReplyGuidanceMinimalChanges = true
	assert.True(t, deploymentOn.ReplyGuidanceActionFirstEnabled(context.Background()),
		"the deployment default from ROUTER_REPLY_GUIDANCE_* activates without an org override")
	assert.True(t, deploymentOn.ReplyGuidanceTerseEnabled(context.Background()))
	assert.True(t, deploymentOn.ReplyGuidanceMinimalChangesEnabled(context.Background()))
	off := flags.WithOverrides(context.Background(), flags.Overrides{
		Bools: map[flags.Key]bool{
			flags.KeyReplyGuidanceActionFirst:    false,
			flags.KeyReplyGuidanceTerse:          false,
			flags.KeyReplyGuidanceMinimalChanges: false,
		},
	})
	assert.False(t, deploymentOn.ReplyGuidanceActionFirstEnabled(off),
		"an org override turns a default-on deployment off")
	assert.False(t, deploymentOn.ReplyGuidanceTerseEnabled(off))
	assert.False(t, deploymentOn.ReplyGuidanceMinimalChangesEnabled(off))
}

func TestNewKeepsServiceDefaults(t *testing.T) {
	formats := ingress.New(0)
	assert.True(t, formats.OpenAIResponsesBroad)
	assert.True(t, formats.CCOrchToolsCrossVendor)
	assert.Equal(t, 3, formats.SearchRequirementDecayTurns)
	assert.False(t, formats.ScopedSearchRequirement)
	assert.False(t, formats.EscapeNormalize)
	assert.False(t, formats.CCTaskToolsCrossVendor)
	assert.False(t, formats.CCAutonomySystemAppend)
	assert.False(t, formats.CCWorkspaceSystemAppend)
	assert.False(t, formats.ReplyGuidanceActionFirst)
	assert.False(t, formats.ReplyGuidanceTerse)
	assert.False(t, formats.ReplyGuidanceMinimalChanges)
	assert.Nil(t, formats.WebSearch)
}
