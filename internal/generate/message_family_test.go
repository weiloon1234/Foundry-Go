package generate

import (
	"reflect"
	"strings"
	"testing"
)

const messageFamilySource = `package sample
//foundry:message keys=hub.heading,hub.question_answer
type HubArgs struct {Place string ` + "`json:\"place\"`" + `}
`

func TestMessageFamilyGenerationWritesAClosedKeyType(t *testing.T) {
	t.Parallel()
	dir := fixture(t, messageFamilySource)
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	first := generatedSnapshot(t, dir)
	output := strings.Join(strings.Fields(first["hub_args_foundry.gen.go"]), " ")
	for _, symbol := range []string{"type HubArgsKey i18n.MessageKey", `HubArgsKeyHubHeading HubArgsKey = "hub.heading"`, `HubArgsKeyHubQuestionAnswer HubArgsKey = "hub.question_answer"`, "func HubArgsMessage(key HubArgsKey) message.Message[HubArgs]", "func HubArgsRegistrations() []message.Registration"} {
		if !strings.Contains(output, symbol) {
			t.Fatal("missing generated message API", symbol)
		}
	}
	if report, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil || len(report.Written) != 0 || !reflect.DeepEqual(first, generatedSnapshot(t, dir)) {
		t.Fatal("message generation is not stable", err)
	}
	write(t, dir, "messages_runtime_test.go", `package sample_test
import("testing";"testing/fstest";sample "foundry.test/generator";"github.com/weiloon1234/Foundry-Go/i18n";"github.com/weiloon1234/Foundry-Go/i18n/message")
func TestGeneratedFamily(t *testing.T){
 locales,_:=i18n.NewLocaleSet("en","en")
 catalog,err:=message.Load(t.Context(),fstest.MapFS{"en/main.json":{Data:[]byte("{\"hub\":{\"heading\":\"About {{place}}\",\"question_answer\":\"In {{place}}\"}}")}},locales,i18n.CatalogOptions{},sample.HubArgsRegistrations()...);if err!=nil{t.Fatal(err)}
 result,err:=sample.HubArgsMessage(sample.HubArgsKeyHubQuestionAnswer).Format(t.Context(),catalog,"en",sample.HubArgs{Place:"Ipoh"});if err!=nil||result.Text!="In Ipoh"{t.Fatal(result,err)}
 unknown:=sample.HubArgsMessage("hub.unknown")
 if _,err:=unknown.Format(t.Context(),catalog,"en",sample.HubArgs{});err==nil{t.Fatal("unknown key formatted")}
 if _,err:=message.Definitions(unknown.Registration());err==nil{t.Fatal("unknown key registered")}
}
`)
	if output, _, err := runFixtureGo(t, dir, "test", "."); err != nil {
		t.Fatalf("generated message family failed: %v\n%s", err, output)
	}
}

func TestMessageKeyTypeCanBeDeclaredInItsOwnPackage(t *testing.T) {
	t.Parallel()
	dir := fixture(t, messageFamilySource+"//foundry:dto\ntype Notice struct{ Key HubArgsKey `json:\"key\"` }\n")
	// Fresh, then again with the declaring output already on disk.
	for range 2 {
		if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := generateFixture(t.Context(), Options{Dir: dir, Check: true}); err != nil {
		t.Fatal(err)
	}
}

func TestMessageFamilyGenerationRefusesWithFileAndLine(t *testing.T) {
	t.Parallel()
	fixtures := newRejectionFixtures(t)
	for name, test := range map[string]struct{ source, message string }{
		"both options":      {"//foundry:message key=a keys=b\ntype Args struct{}", "not both"},
		"repeated key":      {"//foundry:message keys=a.b,a.b\ntype Args struct{}", "repeat"},
		"invalid key":       {"//foundry:message keys=a,Upper\ntype Args struct{}", "semantic keys"},
		"empty key":         {"//foundry:message keys=a,,b\ntype Args struct{}", "semantic keys"},
		"go name collision": {"//foundry:message keys=a.b,a_b\ntype Args struct{}", "both generate the constant ArgsKeyAB"},
		"handwritten":       {"//foundry:message keys=a\ntype Args struct{}\nconst ArgsKeyA=1", "ArgsKeyA"},
		"across types":      {"//foundry:message keys=a\ntype One struct{}\n//foundry:message key=a\ntype Two struct{}", "duplicate message key"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := fixtures.fixture(t, "package sample\n"+test.source+"\n")
			_, err := generateFixture(t.Context(), Options{Dir: dir})
			if err == nil || !strings.Contains(err.Error(), test.message) || !strings.Contains(err.Error(), ".go:") {
				t.Fatal("refusal", err)
			}
			if len(generatedSnapshot(t, dir)) != 0 {
				t.Fatal("invalid message published output")
			}
		})
	}
}
