package cli

import (
	"berthy/internal/api"
	"encoding/json"
	"testing"
)

func TestImageTagsExactSharedFields(t *testing.T) {
	encoded, err := json.Marshal(api.ImageTags{Repository: "example.test/api", Tags: []string{"v1"}})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := decodeImageTags(encoded)
	if !ok || got.Repository != "example.test/api" || len(got.Tags) != 1 || got.Tags[0] != "v1" {
		t.Fatalf("decoded %s: %+v %t", encoded, got, ok)
	}
}
