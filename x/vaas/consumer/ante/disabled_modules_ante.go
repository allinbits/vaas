package ante

import (
	"fmt"
	"strings"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"

	consumertypes "github.com/allinbits/vaas/x/vaas/consumer/types"
)

type DisabledModulesDecorator struct {
	prefixes []string
}

func NewDisabledModulesDecorator(disabledModules ...string) DisabledModulesDecorator {
	return DisabledModulesDecorator{prefixes: disabledModules}
}

func (dmd DisabledModulesDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (newCtx sdk.Context, err error) {
	currHeight := ctx.BlockHeight()
	for _, msg := range tx.GetMsgs() {
		if hasDisabledModuleMsgs(msg, dmd.prefixes...) {
			return ctx, fmt.Errorf("tx contains message types from unsupported modules at height %d", currHeight)
		}

		// Check if there is an attempt to bypass disabled module msg
		// with authz MsgExec, or with the owner's exec
		if nestedDisabledModuleMsgCheck(msg, dmd.prefixes...) {
			return ctx, fmt.Errorf("tx contains message types from unsupported modules at height %d", currHeight)
		}
	}

	return next(ctx, tx, simulate)
}

// nestedDisabledModuleMsgCheck reports whether msg carries a message of a
// disabled module at any depth, through authz's MsgExec or the owner's exec
// in either order: an authz exec of an owner exec, or an owner exec of an
// authz exec.
func nestedDisabledModuleMsgCheck(msg sdk.Msg, prefixes ...string) bool {
	var (
		inner []sdk.Msg
		err   error
	)
	switch m := msg.(type) {
	case *authz.MsgExec:
		inner, err = m.GetMessages()
	case *consumertypes.MsgOwnerExec:
		inner, err = m.GetMsgs()
	default:
		return false
	}
	if err != nil {
		return false
	}
	for _, msg := range inner {
		if hasDisabledModuleMsgs(msg, prefixes...) || nestedDisabledModuleMsgCheck(msg, prefixes...) {
			return true
		}
	}
	return false
}

func hasDisabledModuleMsgs(msg sdk.Msg, prefixes ...string) bool {
	msgType := sdk.MsgTypeURL(msg)

	for _, prefix := range prefixes {
		if strings.HasPrefix(msgType, prefix) {
			return true
		}
	}

	return false
}
