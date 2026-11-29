package reporting

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/i18n"
)

// LabelTemplates supplies the labels shared by the reporting and client fixtures.
func LabelTemplates() map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template {
	return map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{
		"en": {
			MemberIDLabel: {Text: "Member ID"}, MemberNameLabel: {Text: "Name"}, NicknameLabel: {Text: "Nickname"}, StateLabel: {Text: "State"}, BalanceLabel: {Text: "Balance"},
			OrderIDLabel: {Text: "Order ID"}, OrderLabel: {Text: "Order"}, AmountLabel: {Text: "Amount"}, CountLabel: {Text: "Count"}, TotalLabel: {Text: "Total"},
			"reports.numeric_levels.level": {Text: "Level"}, "reports.numeric_levels.wide_level": {Text: "Wide level"},
			"reports.agent_level.member_level": {Text: "Member"}, "reports.agent_level.leader_level": {Text: "Leader"},
			"reports.wide_level.wide_member_level": {Text: "Member"}, "reports.wide_level.wide_leader_level": {Text: "Leader"},
		},
		"ms": {
			MemberIDLabel: {Text: "ID ahli"}, MemberNameLabel: {Text: "Nama"}, NicknameLabel: {Text: "Nama panggilan"}, StateLabel: {Text: "Status"}, BalanceLabel: {Text: "Baki"},
			OrderIDLabel: {Text: "ID pesanan"}, OrderLabel: {Text: "Pesanan"}, AmountLabel: {Text: "Amaun"}, CountLabel: {Text: "Bilangan"}, TotalLabel: {Text: "Jumlah"},
			"reports.numeric_levels.level": {Text: "Tahap"}, "reports.numeric_levels.wide_level": {Text: "Tahap luas"},
			"reports.agent_level.member_level": {Text: "Ahli"}, "reports.agent_level.leader_level": {Text: "Ketua"},
			"reports.wide_level.wide_member_level": {Text: "Ahli"}, "reports.wide_level.wide_leader_level": {Text: "Ketua"},
		},
		"ar": {
			MemberIDLabel: {Text: "معرّف العضو"}, MemberNameLabel: {Text: "الاسم"}, NicknameLabel: {Text: "الاسم المستعار"}, StateLabel: {Text: "الحالة"}, BalanceLabel: {Text: "الرصيد"},
			OrderIDLabel: {Text: "معرّف الطلب"}, OrderLabel: {Text: "الطلب"}, AmountLabel: {Text: "المبلغ"}, CountLabel: {Text: "العدد"}, TotalLabel: {Text: "الإجمالي"},
			"reports.numeric_levels.level": {Text: "المستوى"}, "reports.numeric_levels.wide_level": {Text: "المستوى الموسع"},
			"reports.agent_level.member_level": {Text: "عضو"}, "reports.agent_level.leader_level": {Text: "قائد"},
			"reports.wide_level.wide_member_level": {Text: "عضو"}, "reports.wide_level.wide_leader_level": {Text: "قائد"},
		},
	}
}

// LabelDefinitions declares the parameter-free messages in LabelTemplates.
func LabelDefinitions() []i18n.MessageDefinition {
	messages := LabelTemplates()["en"]
	definitions := make([]i18n.MessageDefinition, 0, len(messages))
	for key := range messages {
		definitions = append(definitions, i18n.MessageDefinition{Key: key})
	}
	return definitions
}

// EnglishCatalog compiles the English labels for an export of the reporting tables alone.
func EnglishCatalog(ctx context.Context) (*i18n.Catalog, error) {
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		return nil, err
	}
	return i18n.NewCatalog(ctx, locales, i18n.CatalogOptions{}, LabelDefinitions(), map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": LabelTemplates()["en"]})
}
