package schema

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestConcurrentValidation(t *testing.T) {
	files, err := FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, file := range files {
		if file.Name() == "connector-common.schema.json" {
			continue
		}
		wg.Go(func() {
			name := strings.TrimSuffix(file.Name(), ".schema.json") + ".json"
			for range 4 {
				if err := Validate(name, []byte(`{"version":1}`)); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
		})
	}
	wg.Wait()
}

func TestCredentialsAreNotEchoed(t *testing.T) {
	for _, tc := range []struct{ name, field string }{
		{"redis", "password"}, {"jenkins", "token"}, {"emqx", "apiSecret"}, {"elasticsearch", "apiKey"},
	} {
		doc := fmt.Sprintf(`{"version":1,"connections":{"guest":{"instance":"guest","%s":"s3cret"}}}`, tc.field)
		err := Validate(tc.name+".json", []byte(doc))
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: accepted or leaked credential", tc.name)
		}
	}
}

func BenchmarkValidate(b *testing.B) {
	data := []byte(`{"version":1,"props":{"defaults":{"limit":50}}}`)
	if err := Validate("config.json", data); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := Validate("config.json", data); err != nil {
			b.Fatal(err)
		}
	}
}
