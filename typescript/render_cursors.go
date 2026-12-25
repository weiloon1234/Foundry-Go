package typescript

import (
	"fmt"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
)

// cursorTypes begins the type ID of every cursor, whatever its owner.
const cursorTypes = contractmeta.CursorPackage + ".Cursor["

// cursors turns the links of a cursor page into the query of the next request.
// An entry without a cursor parameter has no helper.
func (r *renderer) cursors() {
	var operations strings.Builder
	for _, op := range r.document.HTTP {
		var names []string
		for _, parameter := range op.Query {
			if strings.HasPrefix(string(parameter.Type), cursorTypes) && !parameter.Repeated {
				names = append(names, quote(parameter.Name))
			}
		}
		if len(names) != 0 {
			fmt.Fprintf(&operations, "  %s: [%s],\n", quote(op.Name), strings.Join(names, ", "))
		}
	}
	if operations.Len() == 0 {
		return
	}
	fmt.Fprintf(&r.out, `
const cursorParameters = {
%s} as const;
type cursorFields<K extends keyof typeof cursorParameters> = Pick<OperationInputs[K]["query"], Extract<keyof OperationInputs[K]["query"], (typeof cursorParameters)[K][number]>>;
/**
 * The cursor of a page link as query fields of its operation, to spread over the
 * filters of the request that returned the link: { ...filters,
 * ...cursorQuery("ordersList", page.links.next) }. A null link gives undefined, and
 * the request then reads the first page: check the link first. A link without a cursor throws.
 */
export function cursorQuery<K extends keyof typeof cursorParameters>(operation: K, link: string | null | undefined): cursorFields<K> | undefined {
  if (link === null || link === undefined) return undefined;
  const search = new URL(link, "https://foundry.invalid").searchParams, names: readonly string[] = cursorParameters[operation];
  const cursors = names.filter(name => search.get(name)).map(name => [name, search.get(name)]);
  if (cursors.length === 0) %s("", "cursor_link");
  return Object.fromEntries(cursors) as unknown as cursorFields<K>;
}
`, operations.String(), r.ref("reject"))
}
