package i18n

// LabelState is how a catalogue answers for one label key in one locale. The
// zero value is LabelUndeclared, so an unanswered question never reads as resolved.
type LabelState uint8

const (
	// LabelUndeclared means the catalogue declares no message with the key. A nil
	// or invalid catalogue declares nothing.
	LabelUndeclared LabelState = iota
	// LabelParameterized means the key names a message that needs parameters, so
	// it cannot be rendered as a label.
	LabelParameterized
	// LabelUntranslated means the key is a declared parameter-free message, but
	// the locale and its supported parents have no template for it. An
	// unsupported locale has no template either.
	LabelUntranslated
	// LabelResolved means the locale or a supported parent has a template.
	LabelResolved
)

// LabelStateOf reports how the catalogue answers for a label key in locale. A
// regional locale inherits the templates of its supported parents, as run-time
// formatting does; a default or configured fallback in another language does not
// answer for it.
func (c *Catalog) LabelStateOf(locale LocaleID, key MessageKey) LabelState {
	if c.Validate() != nil {
		return LabelUndeclared
	}
	definition, exists := c.definitions[key]
	if !exists {
		return LabelUndeclared
	}
	if len(definition.Parameters) != 0 {
		return LabelParameterized
	}
	if !c.locales.Contains(locale) {
		return LabelUntranslated
	}
	for _, candidate := range c.locales.appendChain(nil, locale, locale) {
		if _, exists := c.messages[candidate][key]; exists {
			return LabelResolved
		}
	}
	return LabelUntranslated
}
