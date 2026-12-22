package invalid

import "foundry.test/consumer/localization"

func invalid(key string) { _ = localization.SectionArgsMessage(key) }
