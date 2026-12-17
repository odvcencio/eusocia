// Package examples provides the workflow bundled with eusocia init.
package examples

import "embed"

// Starter is a local workflow with no project dependencies.
//
//go:embed pipeline.eus
var Starter string

// Workflows contains the complete, downloadable examples.
//
//go:embed *.eus
var Workflows embed.FS

// Data contains bundled input data used by the examples.
//go:embed orders.csv
var Data embed.FS
