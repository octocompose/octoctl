// Package git handles chart repository references, mirroring, and sparse clones.
//
// Checkout resets the sparse-checkout set on every call, so callers with
// several chart paths from one revision must pass them all in one call
// (batched), or the last call evicts the others.
package git
