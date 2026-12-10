package profiles

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/testutil"
)

// A refused provider id is reported under the field the caller sent it in.
func TestAssertProviderOwned_NamesTheField(t *testing.T) {
	t.Parallel()
	pool := testutil.Pool(t)
	q := store.New(pool)
	svc := NewService(q, pool, crypto.Nop{})
	ctx := context.Background()

	missing, _ := uuid.NewV7()
	caller, _ := uuid.NewV7()
	for _, field := range []string{fieldTitleProvider, fieldCompressionProvider} {
		err := svc.assertProviderOwned(ctx, field, missing, caller)
		if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), field+" not found") {
			t.Errorf("%s: got %v", field, err)
		}
		other := fieldCompressionProvider
		if field == other {
			other = fieldTitleProvider
		}
		if strings.Contains(err.Error(), other) {
			t.Errorf("%s: message names %s: %v", field, other, err)
		}
	}
}
