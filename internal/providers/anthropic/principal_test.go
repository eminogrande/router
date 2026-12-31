package anthropic_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/providers/anthropic"
)

func TestAnthropicClientDeploymentPrincipal(t *testing.T) {
	first := anthropic.NewClient("sk-ant-first", "https://a.example")
	same := anthropic.NewClient("sk-ant-first", "https://a.example")
	diffKey := anthropic.NewClient("sk-ant-second", "https://a.example")
	diffURL := anthropic.NewClient("sk-ant-first", "https://b.example")

	assert.Equal(t, first.DeploymentPrincipal(), same.DeploymentPrincipal())
	assert.NotEmpty(t, first.DeploymentPrincipal())
	assert.NotEqual(t, first.DeploymentPrincipal(), diffKey.DeploymentPrincipal())
	assert.NotEqual(t, first.DeploymentPrincipal(), diffURL.DeploymentPrincipal())
	assert.NotContains(t, first.DeploymentPrincipal(), "sk-ant-first")
	assert.Empty(t, anthropic.NewClient("", "https://a.example").DeploymentPrincipal())
}
