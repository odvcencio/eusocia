// Package kudajournal folds one journal revision into caller-owned state.
// The journal bridge resolves immutable payloads, interns names and compares
// every accepted prefix with the authoritative Go replay.
package kudajournal

//go:generate kuda build --no-cache --emit-go=reducer_gen.go reducer.kd
