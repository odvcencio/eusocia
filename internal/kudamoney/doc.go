// Package kudamoney parses decimal USD digits into exact integer micro-USD.
// The public API and compiler choose the syntax and render their own errors.
package kudamoney

//go:generate kuda build --no-cache --emit-go=money_gen.go money.kd
