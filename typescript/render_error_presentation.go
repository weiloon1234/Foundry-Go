package typescript

import (
	"fmt"
	"slices"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
)

func hasStrictErrors(document manifest.Document) bool {
	return slices.ContainsFunc(document.HTTP, func(op manifest.Operation) bool { return op.ErrorVariants != nil })
}

// Use the HTTP owner's normalized status/code pairs for both runtime admission
// and the static discriminated union. Each entry gets its own projected table.
func (r *renderer) strictErrors() {
	r.out.WriteString("\nconst strictErrors = {\n")
	for _, op := range r.document.HTTP {
		if p := op.ErrorVariants; p != nil {
			fmt.Fprintf(&r.out, "  [%s]: { shape: %s, field: %s, variants: [", quote(op.Name), quote(string(p.Shape)), quote(p.Field))
			for i, v := range p.Variants {
				if i != 0 {
					r.out.WriteString(", ")
				}
				fmt.Fprintf(&r.out, "[%d, %s]", v.Status, quote(string(v.Code)))
			}
			r.out.WriteString("] },\n")
		}
	}
	r.out.WriteString("} as const;\n")
	fmt.Fprintf(&r.out, "type strictErrorVariant<Shape, Field extends string, Pair> = Pair extends readonly [infer Status extends number, infer Code extends string] ? %s & { readonly status: Status; readonly code: Code; readonly response: Shape & { readonly [K in Field]: Code } } : never;\n", r.ref("APIError"))
}
