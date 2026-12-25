package translations

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unsafe"

	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/validation"
)

type handleOwner struct{ ID int64 }

// A write refuses NUL too, and the length rule must not claim that the text is too long.
func TestSlotRulesNameOneCauseForEachText(t *testing.T) {
	options := Options{MaxBytes: 100, Require: i18n.DefaultLocale}
	slot := textSlot[handleOwner, int64]{field: Field[handleOwner, int64]{definition: &definition[handleOwner, int64]{options: options}}, manager: &Manager{catalog: testLocales(t)}}
	for name, rule := range map[string]validation.Rule[map[i18n.LocaleID]string]{"complete": slot.rule(), "partial": slot.mergeRule()} {
		for text, want := range map[string]validation.RuleID{"a\x00b": "foundry.not_matches", strings.Repeat("a", 101): "foundry.max_bytes"} {
			var refused *validation.Errors
			err := validation.Check(rule, t.Context(), map[i18n.LocaleID]string{"en": text}, validation.DefaultLimits())
			if !errors.As(err, &refused) || len(refused.Issues()) != 1 || refused.Issues()[0].Path != "/en" || string(refused.Issues()[0].Code) != string(want) {
				t.Errorf("%s: want only %s: %v", name, want, err)
			}
		}
	}
}

// The application's declaration is a value, so it is not called.
func TestUnboundSlotNamesHowToBindIt(t *testing.T) {
	slot := textSlot[handleOwner, int64]{binding: extensions.SlotBinding[handleOwner, int64, Text]{Field: "Title"}}
	if err := slot.unbound(); !strings.Contains(err.Error(), "<Model>Extensions.From(runtime)") {
		t.Fatal("unbound slot names no existing declaration", err)
	}
}

func TestHandleSaveBoundaryKeepsConcreteOwnerAndLocales(t *testing.T) {
	sentinel := errors.New("write failed")
	calls := 0
	slot := TextHandle[handleOwner, int64]{core: &textHandleCore{save: func(_ context.Context, owner unsafe.Pointer, input map[i18n.LocaleID]string) error {
		calls++
		if *(*handleOwner)(owner) != (handleOwner{ID: 7}) || len(input) != 1 || input["en"] != "text" {
			t.Fatal("typed arguments changed")
		}
		return sentinel
	}}}
	if err := slot.Save(t.Context(), handleOwner{ID: 7}, map[i18n.LocaleID]string{"en": "text"}); err != sentinel || calls != 1 {
		t.Fatal("write outcome changed", err, calls)
	}
}
