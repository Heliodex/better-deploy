package main

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestConfigResponseEncodesEmptyArrays(t *testing.T) {
	data, err := json.Marshal(configResponse(appConfig{}))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(data), "null") {
		t.Errorf("config response has a null list, which the panel rejects: %s", data)
	}
}
