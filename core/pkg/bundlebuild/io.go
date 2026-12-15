package bundlebuild

import (
	"encoding/json"
	"fmt"
	"os"
)

func readFile(p string) ([]byte, error) { return os.ReadFile(p) }

func readJSON(p string) (json.RawMessage, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("%s is not valid JSON", p)
	}
	return json.RawMessage(b), nil
}
