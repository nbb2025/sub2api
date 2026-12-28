package main

import (
	"os"
	"testing"
)

func TestVideoLTAdminSourceMatchesRegistry(t *testing.T) {
	data, err := os.ReadFile("../../../frontend/src/constants/hfsyVideoModels.generated.ts")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != adminModule() {
		t.Fatal("run go generate ./cmd/video-lt-catalog to refresh the admin model catalog")
	}
}
