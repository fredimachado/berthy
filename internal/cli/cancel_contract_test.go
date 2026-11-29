package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"berthy/internal/api"
)

func TestCancelUsesSharedPlan(t *testing.T) {
	data, err := json.Marshal(api.CancelPlan{OperationID: "op1", Kind: "deploy", Accepted: true})
	if err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := reportCancel(context.Background(), nil, nil, "", "", data, commandFlags{dry: true}, &out, &errout); code != 0 || out.String() != "cancel of deploy would be accepted: the operation stops and is taken back\n" {
		t.Fatalf("exit %d out %q err %q", code, out.String(), errout.String())
	}
}
