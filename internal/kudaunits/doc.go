// Package kudaunits decodes exact Eusocia duration and byte-size literals.
// The compiler renders diagnostics using the status and original byte offset.
package kudaunits

//go:generate kuda build --no-cache --emit-go=units_gen.go units.kd
