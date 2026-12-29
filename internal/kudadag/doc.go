// Package kudadag finds dependency cycles in a dense, name-ordered graph.
// The compiler supplies caller-owned buffers and maps witness IDs to spans.
package kudadag

//go:generate kuda build --no-cache --emit-go=dag_gen.go dag.kd
