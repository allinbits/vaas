package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The refusal covers the whole of authz and feegrant, by type URL, so it
// holds in an app that wires either module; neither is a dependency here.
func TestDelegatesTheAuthority(t *testing.T) {
	for _, typeURL := range []string{
		"/cosmos.authz.v1beta1.MsgGrant",
		"/cosmos.authz.v1beta1.MsgRevoke",
		"/cosmos.feegrant.v1beta1.MsgGrantAllowance",
		"/cosmos.feegrant.v1beta1.MsgRevokeAllowance",
		"/cosmos.feegrant.v1beta1.MsgPruneAllowances",
	} {
		require.True(t, delegatesTheAuthority(typeURL), typeURL)
	}
	for _, typeURL := range []string{
		"/ibc.core.client.v1.MsgUpdateParams",
		"/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade",
		"/vaas.consumer.v1.MsgUpdateParams",
		"/cosmos.authzextra.v1.MsgFoo",
	} {
		require.False(t, delegatesTheAuthority(typeURL), typeURL)
	}
}
