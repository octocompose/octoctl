package operator

import (
	"fmt"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator/docker"
	"github.com/octocompose/octoctl/internal/operator/incus"
	"github.com/octocompose/octoctl/internal/operator/nerdctl"
	"github.com/octocompose/octoctl/internal/operator/podman"
)

// All returns all built-in operators in reverse-popularity ranking order.
func All(eng *octo.Engine) []octo.Operator {
	return []octo.Operator{
		incus.New(eng),
		nerdctl.New(eng),
		podman.New(eng),
		docker.New(eng),
	}
}

// NewOperator constructs the named built-in operator, or returns octo.ErrUnknownOperator.
func NewOperator(name string, eng *octo.Engine) (octo.Operator, error) {
	switch name {
	case "incus":
		return incus.New(eng), nil
	case "nerdctl":
		return nerdctl.New(eng), nil
	case "podman":
		return podman.New(eng), nil
	case "docker":
		return docker.New(eng), nil
	default:
		return nil, fmt.Errorf("%w: %s", octo.ErrUnknownOperator, name)
	}
}
