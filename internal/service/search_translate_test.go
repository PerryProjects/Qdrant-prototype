package service_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/config"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/logging"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

func translatingService(m *mem, cfg config.Search) *service.Search {
	return service.NewSearch(
		service.SearchDeps{
			Embedder:   m,
			Vectors:    m,
			Images:     m,
			Blobs:      m,
			Log:        logging.Nop(),
			Model:      "m1",
			Translator: m,
		},
		cfg, time.Minute)
}

func TestSearchEmbedsTheEnglishTranslation(t *testing.T) {
	t.Parallel()
	m := newMem()
	m.translations = map[string]string{"Hund am Strand": "dog on the beach"}
	res, err := translatingService(m, config.Search{}).Search(context.Background(), me(), " Hund am Strand ", 5)
	if err != nil || res.Query != "Hund am Strand" || res.Translated != "dog on the beach" {
		t.Fatalf("%+v %v", res, err)
	}
	if len(m.embedded) != 1 || m.embedded[0] != "dog on the beach" {
		t.Fatalf("the sidecar must get the translation, got %v", m.embedded)
	}
}

func TestAQueryThatIsAlreadyEnglishIsEmbeddedAsTyped(t *testing.T) {
	t.Parallel()
	m := newMem()
	m.translations = map[string]string{"Red Sports Car": "red sports car"} // same text, other case
	res, err := translatingService(m, config.Search{}).Search(context.Background(), me(), "Red Sports Car", 5)
	if err != nil || res.Translated != "" || len(m.embedded) != 1 || m.embedded[0] != "Red Sports Car" {
		t.Fatalf("%+v %v %v", res, err, m.embedded)
	}
}

func TestAFailedTranslationFallsBackAndIsNotCached(t *testing.T) {
	t.Parallel()
	m := newMem()
	m.translateErr = fmt.Errorf("sidecar: %w", domain.ErrBackendDown)
	s := translatingService(m, config.Search{CacheSize: 10})
	res, err := s.Search(context.Background(), me(), "Hund", 5)
	if err != nil || res.Translated != "" || m.embedded[0] != "Hund" {
		t.Fatalf("a failed translation must not fail the search: %+v %v %v", res, err, m.embedded)
	}
	if _, err = s.Search(context.Background(), me(), "Hund", 5); err != nil || m.translateCalls.Load() != 2 {
		t.Fatalf("the fallback must not be cached (translator calls %d): %v", m.translateCalls.Load(), err)
	}

	// The model comes back: the next search translates, and that result is cached.
	m.translateErr, m.translations = nil, map[string]string{"Hund": "dog"}
	for range 2 {
		if res, err = s.Search(context.Background(), me(), "Hund", 5); err != nil || res.Translated != "dog" {
			t.Fatalf("%+v %v", res, err)
		}
	}
	if m.translateCalls.Load() != 3 || m.embedCalls.Load() != 3 {
		t.Fatalf(
			"translator calls %d, embeddings %d; the third search must come from the cache",
			m.translateCalls.Load(),
			m.embedCalls.Load(),
		)
	}
}

func TestAnUnexpectedTranslatorErrorAlsoFallsBack(t *testing.T) {
	t.Parallel()
	m := newMem()
	m.translateErr = errors.New("unusable answer")
	if res, err := translatingService(
		m,
		config.Search{},
	).Search(context.Background(), me(), "Hund", 5); err != nil ||
		res.Translated != "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestSearchWithoutATranslatorIsUnchanged(t *testing.T) {
	t.Parallel()
	m := newMem()
	m.translations = map[string]string{"Hund": "dog"}
	res, err := searchService(m, config.Search{}).Search(context.Background(), me(), "Hund", 5)
	if err != nil || res.Translated != "" || m.translateCalls.Load() != 0 || m.embedded[0] != "Hund" {
		t.Fatalf("%+v %v", res, err)
	}
}
