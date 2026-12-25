package generate

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/modelmeta"
)

// scaffoldModelSlots reuses the extension kind and naming rules without depending
// on generated model declarations.
func scaffoldModelSlots(o ScaffoldOptions) []extensionSlot {
	var result []extensionSlot
	for _, group := range []struct {
		names []string
		kind  string
	}{
		{o.Translated, textSlot}, {o.Attachment, oneSlot}, {o.Attachments, manySlot}, {o.Metadata, valueSlot},
	} {
		for _, name := range group.names {
			result = append(result, extensionSlot{name: name, stored: snake(name), kind: group.kind})
		}
	}
	return result
}

func renderORMModel(pkg string, o ScaffoldOptions) (string, error) {
	imports, err := developerScaffoldImports(o)
	if err != nil {
		return "", err
	}
	var s strings.Builder
	fmt.Fprintf(&s, "package %s\n\nimport (\n", pkg)
	for _, path := range imports {
		fmt.Fprintf(&s, "%q\n", path)
	}
	s.WriteString(")\n\n")
	name := o.Name
	names, err := allocateScaffoldModelNames(o)
	if err != nil {
		return "", err
	}
	table := names.table
	key := "model.ID[" + name + "]"
	slots := scaffoldModelSlots(o)
	valueType := func(slot extensionSlot) string {
		switch slot.kind {
		case textSlot:
			return "translations.Text"
		case oneSlot, manySlot:
			return "attachments." + slot.kind + "[" + name + "]"
		default:
			return "metadata.Value[" + names.metadata[slot.name] + "]"
		}
	}
	fmt.Fprintf(&s, "//foundry:model table=%s key=ID var=%s\ntype %s struct {\nID %s\n", o.Table, table, name, key)
	for _, slot := range slots {
		tag := ""
		if modelTableMember(slot.name) {
			tag = fmt.Sprintf(" `foundry:%q`", "member="+scaffoldSlotMember(slot, slots))
		}
		fmt.Fprintf(&s, "// %s holds %s. Example: record.%s.IsLoaded().\n%s %s%s\n", slot.name, extensionSlotDescription(slot), slot.name, slot.name, valueType(slot), tag)
	}
	s.WriteString("}\n\n")
	fmt.Fprintf(&s, "func %s() []orm.CheckedTable { return []orm.CheckedTable{%s} }\n", names.tables, table)
	for _, slot := range slots {
		if slot.kind == valueSlot {
			fmt.Fprintf(&s, "\n//foundry:dto\ntype %s struct{}\n", names.metadata[slot.name])
		}
	}
	if len(slots) == 0 {
		return s.String(), nil
	}
	if o.Disk != "" {
		fmt.Fprintf(&s, "\nvar %s=storage.DefineDisk(%q)\n", names.disk, o.Disk)
	}
	fmt.Fprintf(&s, "\nvar %s=extensions.DefineORMOwner(%q,%s,extensions.OwnerOptions{StorageModel:%q})\n", names.owner, o.Table, modelmeta.IdentityVariable(table), o.Table)
	fmt.Fprintf(&s, "\ntype %s struct {\n", names.extensionType)
	for _, slot := range slots {
		typ := "translations.TextHandle[" + name + "," + key + "]"
		if slot.kind == oneSlot || slot.kind == manySlot {
			typ = "attachments." + slot.kind + "Handle[" + name + "," + key + "]"
		}
		if slot.kind == valueSlot {
			typ = "metadata.ValueHandle[" + name + "," + key + "," + names.metadata[slot.name] + "]"
		}
		fmt.Fprintf(&s, "%s %s\n", slot.name, typ)
	}
	s.WriteString("}\n\n")
	fmt.Fprintf(&s, "var %s=%s{\n", names.extensions, names.extensionType)
	for _, slot := range slots {
		binding := fmt.Sprintf("extensions.BindSlot(%s.Key(),%s.%s)", table, table, scaffoldSlotMember(slot, slots))
		switch slot.kind {
		case textSlot:
			fmt.Fprintf(&s, "%s:translations.TextOf(%s,%q,translations.Options{},%s),\n", slot.name, names.owner, slot.stored, binding)
		case oneSlot, manySlot:
			fmt.Fprintf(&s, "%s:attachments.%sOf(%s,%q,attachments.Policy{Disk:%s,Accepted:[]storage.MediaType{}},%s),\n", slot.name, slot.kind, names.owner, slot.stored, names.disk, binding)
		case valueSlot:
			codec, _ := jsonDescriptorNames(names.metadata[slot.name])
			fmt.Fprintf(&s, "%s:metadata.ValueOf(%s,%q,metadata.Spec[%s]{},%s(),%s),\n", slot.name, names.owner, slot.stored, names.metadata[slot.name], codec, binding)
		}
	}
	s.WriteString("}\n\n")
	fmt.Fprintf(&s, "func (d %s) From(runtime slots.Runtime) %s {\n", names.extensionType, names.extensionType)
	for _, slot := range slots {
		manager := "Attachments"
		if slot.kind == textSlot {
			manager = "Translations"
		}
		if slot.kind == valueSlot {
			manager = "Metadata"
		}
		fmt.Fprintf(&s, "d.%s=d.%s.From(runtime.%s)\n", slot.name, slot.name, manager)
	}
	s.WriteString("return d\n}\n\n")
	fmt.Fprintf(&s, "func (d %s) All() []orm.Relation[%s] {return []orm.Relation[%s]{\n", names.extensionType, name, name)
	for _, slot := range slots {
		fmt.Fprintf(&s, "d.%s.Relation(%s.%s),\n", slot.name, table, scaffoldSlotMember(slot, slots))
	}
	s.WriteString("}}\n\n")
	fmt.Fprintf(&s, "func %s() slots.Declaration {return slots.DeclareORM(%s,slots.Parts{\n", names.declaration, names.owner)
	for _, group := range []struct {
		field, pkg string
		kinds      []string
	}{{"Translations", "translations", []string{textSlot}}, {"Attachments", "attachments", []string{oneSlot, manySlot}}, {"Metadata", "metadata", []string{valueSlot}}} {
		var entries []string
		for _, slot := range slots {
			for _, kind := range group.kinds {
				if slot.kind == kind {
					entries = append(entries, names.extensions+"."+slot.name+".Registration()")
				}
			}
		}
		if len(entries) > 0 {
			fmt.Fprintf(&s, "%s:[]%s.Registration{%s},\n", group.field, group.pkg, strings.Join(entries, ","))
		}
	}
	s.WriteString("Slots:[]extensions.SlotDescription{\n")
	for _, slot := range slots {
		fmt.Fprintf(&s, "%s.%s.Describe(),\n", names.extensions, slot.name)
	}
	s.WriteString("},\n})}\n")
	return s.String(), nil
}

func scaffoldSlotMember(slot extensionSlot, slots []extensionSlot) string {
	if !modelTableMember(slot.name) {
		return slot.name
	}
	used := make(map[string]bool, len(slots))
	for _, s := range slots {
		used[s.name] = true
	}
	base := slot.name + "Slot"
	for i := 0; ; i++ {
		name := base
		if i > 0 {
			name += strconv.Itoa(i)
		}
		if !used[name] && !modelTableMember(name) {
			return name
		}
	}
}
