// Package parser parses Eusocia source into gotreesitter concrete
// syntax trees using the deterministic grammar compiled into
// eusocia.bin. It never imports grammargen.
package parser

import (
	_ "embed"
	"fmt"
	"sync"

	"github.com/odvcencio/gotreesitter"
)

//go:embed eusocia.bin
var eusociaBlob []byte

// Blob returns a copy of the compiled grammar used by Parse.
func Blob() []byte { return append([]byte(nil), eusociaBlob...) }

var (
	loadOnce       sync.Once
	loadedLanguage *gotreesitter.Language
	loadedPool     *gotreesitter.ParserPool
	loadErr        error
)

func ensureLanguageLoaded() {
	loadOnce.Do(func() {
		if len(eusociaBlob) == 0 {
			loadErr = fmt.Errorf("parser: embedded eusocia.bin is empty")
			return
		}
		lang, err := gotreesitter.LoadLanguage(eusociaBlob)
		if err != nil {
			loadErr = fmt.Errorf("parser: load embedded language: %w", err)
			return
		}
		if lang == nil {
			loadErr = fmt.Errorf("parser: load embedded language: gotreesitter returned nil language")
			return
		}
		loadedLanguage = lang
		loadedPool = gotreesitter.NewParserPool(lang)
		if loadedPool == nil {
			loadErr = fmt.Errorf("parser: gotreesitter returned nil parser pool")
			loadedLanguage = nil
			return
		}
	})
}

// Language returns the shared Eusocia language, loading the embedded
// eusocia.bin blob exactly once. It returns nil if loading failed; call
// LanguageLoadError for the cause.
func Language() *gotreesitter.Language {
	ensureLanguageLoaded()
	return loadedLanguage
}

// LanguageLoadError returns the error encountered while loading the
// embedded language, if any.
func LanguageLoadError() error {
	ensureLanguageLoaded()
	return loadErr
}

// parserPool returns the shared, concurrency-safe parser pool, or nil
// if the language failed to load.
func parserPool() *gotreesitter.ParserPool {
	ensureLanguageLoaded()
	return loadedPool
}
