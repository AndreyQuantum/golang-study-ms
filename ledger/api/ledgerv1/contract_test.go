package ledgerv1_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
)

// Каждому методу ledger.Service соответствует RPC с тем же именем и наоборот: gateway получает через gRPC весь сервис.
func TestServiceCoversLedgerService(t *testing.T) {
	iface := reflect.TypeFor[ledger.Service]()
	var want []string
	for i := range iface.NumMethod() {
		want = append(want, iface.Method(i).Name)
	}

	var got []string
	for _, m := range ledgerv1.LedgerService_ServiceDesc.Methods {
		got = append(got, m.MethodName)
	}
	slices.Sort(want)
	slices.Sort(got)
	assert.Equal(t, want, got)
	assert.Empty(t, ledgerv1.LedgerService_ServiceDesc.Streams, "потоковых методов нет")
	assert.Equal(t, "ledger.v1.LedgerService", ledgerv1.LedgerService_ServiceDesc.ServiceName)
}
