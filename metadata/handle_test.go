package metadata

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unsafe"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
)

type handleOwner struct{ ID int64 }
type handleInput struct{ Label string }

// The application's declaration is a value, so it is not called.
func TestSlotFaultsNameTheDeclarationToChange(t *testing.T) {
	slot := valueSlot[handleOwner, int64, handleInput]{binding: extensions.SlotBinding[handleOwner, int64, Value[handleInput]]{Field: "Meta"}}
	if err := slot.unbound(); !strings.Contains(err.Error(), "<Model>Extensions.From(runtime)") {
		t.Fatal("unbound slot names no existing declaration", err)
	}
	untyped := defineValue(extensiontest.Members, "theme", Spec[string]{}, contract.JSON[string]{}, extensions.SlotBinding[extensiontest.Member, int64, Value[string]]{Field: "Theme"})
	if err := untyped.validate(); err == nil || !strings.Contains(err.Error(), "metadata.Spec.JSON in <Model>Extensions") {
		t.Fatal("missing contract names no existing declaration", err)
	}
}

func TestHandleSaveBoundaryKeepsConcreteOwnerAndValue(t *testing.T) {
	sentinel := errors.New("write failed")
	calls := 0
	slot := ValueHandle[handleOwner, int64, handleInput]{core: &valueHandleCore{save: func(_ context.Context, owner, input unsafe.Pointer) error {
		calls++
		if *(*handleOwner)(owner) != (handleOwner{ID: 7}) || *(*handleInput)(input) != (handleInput{Label: "value"}) {
			t.Fatal("typed arguments changed")
		}
		return sentinel
	}}}
	if err := slot.Save(t.Context(), handleOwner{ID: 7}, handleInput{Label: "value"}); err != sentinel || calls != 1 {
		t.Fatal("write outcome changed", err, calls)
	}
}
