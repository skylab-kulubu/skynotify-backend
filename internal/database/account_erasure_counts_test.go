package database

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// A counter a step writes but accountErasureCounts leaves out would make
// PublicCounts refuse every receipt that has it: the erasure an event asked
// for would roll back and end in the dead-letter queue. The catalog's example
// reply to core names the same counters.
func TestEveryErasureCounterIsPublic(t *testing.T) {
	for _, steps := range [][]erasureStep{{closeTrackingTokensStep}, keepNamesSteps, dropNamesSteps, dropAddressSteps} {
		for _, step := range steps {
			if step.count != "" && !slices.Contains(accountErasureCounts, step.count) {
				t.Errorf("%s counts %s, which is not in accountErasureCounts", step.name, step.count)
			}
		}
	}

	var doc struct {
		Components struct {
			Messages map[string]struct {
				Examples []struct {
					Payload struct {
						Data struct {
							Counts map[string]int64 `json:"counts"`
						} `json:"data"`
					} `json:"payload"`
				} `json:"examples"`
			} `json:"messages"`
		} `json:"components"`
	}
	raw, err := os.ReadFile("../../asyncapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	examples := doc.Components.Messages["SkyNotifyAccountErasureCompleted"].Examples
	if len(examples) != 1 {
		t.Fatalf("%d examples of the reply", len(examples))
	}
	counts := examples[0].Payload.Data.Counts
	for _, key := range accountErasureCounts {
		if _, ok := counts[key]; !ok {
			t.Errorf("asyncapi.json's example reply has no %s", key)
		}
	}
	if len(counts) != len(accountErasureCounts) {
		t.Errorf("asyncapi.json's example reply has %d counters, accountErasureCounts %d", len(counts), len(accountErasureCounts))
	}
}
