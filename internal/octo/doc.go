// Package octo provides the core execution engine, hook runner, and operator
// interface. The render step is injected (RenderFunc) by cmd: an engine without
// it fails renders with ErrNoRenderStep.
package octo
