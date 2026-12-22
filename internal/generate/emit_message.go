package generate

// emitMessageFamily writes a keys= declaration: the closed key type, one
// constant per key, the message of a key and every registration.
func (e *emitter) emitMessageFamily(declaration dtoDeclaration) {
	message := e.use(framework + "/i18n/message")
	i18nAlias := e.use(framework + "/i18n")
	options := declaration.message
	name, keyType := declaration.name, declaration.name+"Key"
	cached := "foundry" + name + "Messages"
	argument := e.localName("key")
	e.line("// %s is a declared message key of %s. A string variable does not", keyType, name)
	e.line("// convert to it implicitly.")
	e.line("type %s %s.MessageKey", keyType, i18nAlias)
	e.line("// The message keys declared for %s.", name)
	e.line("const (")
	for _, entry := range options.family {
		e.line("// %s is the %q message.", entry.constant, entry.key)
		e.line("%s %s=%q", entry.constant, keyType, entry.key)
	}
	e.line(")")
	e.line("// %sMessage returns the message of a declared key, with this declaration's", name)
	e.line("// exact argument type. A value that is none of the %s constants returns", keyType)
	e.line("// an invalid message whose every operation and registration fails.")
	e.line("// Example: %sMessage(%s)", name, options.family[0].constant)
	e.line("func %sMessage(%s %s)%s.Message[%s]{return %s()[%s]}", name, argument, keyType, message, name, cached, argument)
	e.line("// %sRegistrations returns the catalog registration of every declared key.", name)
	e.line("// Example: message.Definitions(%sRegistrations()...)", name)
	e.line("func %sRegistrations()[]%s.Registration{return []%s.Registration{", name, message, message)
	for _, entry := range options.family {
		e.line("%sMessage(%s).Registration(),", name, entry.constant)
	}
	e.line("}}")
	e.line("var %s=%s.OnceValue(func()map[%s]%s.Message[%s]{return map[%s]%s.Message[%s]{", cached, e.use("sync"), keyType, message, name, keyType, message, name)
	for _, entry := range options.family {
		e.line("%s:%s.Define(%q,%sJSON(),%s.Options{Plural:%q,Kind:%q}),", entry.constant, message, entry.key, name, message, options.plural, options.kind)
	}
	e.line("}})")
}
