package proto

import "sort"

// SmeltInputsFor returns all vanilla item IDs that smelt/cook into `output` in any furnace-family station.
// Generated directly from the codegen smelting table (no hand-maintained list).
func SmeltInputsFor(output string) []string {
	output = normalizeSmeltStation(output)
	seen := map[string]bool{}
	var out []string
	for _, m := range smeltingRecipesByStation {
		for in, rec := range m {
			if rec.Output == output && !seen[in] {
				seen[in] = true
				out = append(out, in)
			}
		}
	}
	sort.Strings(out)
	return out
}
