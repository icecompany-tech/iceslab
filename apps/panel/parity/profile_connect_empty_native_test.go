package parity_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestNativeProfileTestConnectEmptyTargets(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		profileID := uuid.New()
		f.exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'connect empty fixture','xray','{}')", profileID)
		f.cleanup(func() { f.exec("DELETE FROM profiles WHERE id=$1", profileID) })

		key := f.token(`["profiles:write"]`, nil)
		status, body := f.call(http.MethodPost, "/api/profiles/"+profileID.String()+"/test-connect", key, "{}")
		if status != http.StatusOK {
			t.Fatalf("empty profile test-connect status=%d", status)
		}
		results, ok := body["results"].([]any)
		if !ok || results == nil || len(results) != 0 {
			t.Fatalf("empty profile test-connect results=%#v", body["results"])
		}
	})
}
