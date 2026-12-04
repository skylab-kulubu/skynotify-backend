package realm

import "testing"

func TestDocumentPutsTheDeploymentsRealmInTheOAuthAddresses(t *testing.T) {
	doc := []byte(`{"tokenUrl": "https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token", "x": "https://e.yildizskylab.com/realms/e-skylab-other"}`)
	got := Document(doc, "https://e.yildizskylab.com/realms/e-skylab-sandbox/")
	want := `{"tokenUrl": "https://e.yildizskylab.com/realms/e-skylab-sandbox/protocol/openid-connect/token", "x": "https://e.yildizskylab.com/realms/e-skylab-other"}`
	if got != want {
		t.Errorf("Document = %s", got)
	}
	if Document(doc, "") != string(doc) {
		t.Error("an empty realm changed the document")
	}
}
