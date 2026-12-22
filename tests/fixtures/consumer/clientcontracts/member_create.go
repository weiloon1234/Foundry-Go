package clientcontracts

import (
	"context"
	"errors"

	"foundry.test/consumer/localization"
	"foundry.test/consumer/models"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
)

//foundry:dto http=body
type CreateMember struct {
	Name string `json:"name"`
}

//foundry:dto http=response
type MemberCreated struct {
	ID model.ID[models.User] `json:"id"`
}

// doc-example:begin http-application-errors-member-exists-details

//foundry:dto
type MemberExistsDetails struct {
	ExistingMemberID model.ID[models.User] `json:"existing_member_id"`
	Existing         MemberConflictState   `json:"existing"`
}

//foundry:dto
type MemberConflictState struct {
	Name  string              `json:"name"`
	State localization.Status `json:"state"`
}

var MemberExists = foundryhttp.DefineErrorDetails(
	"member_exists", 409, "The member already exists.", MemberExistsDetailsJSON(),
)
var RegistrationClosed = foundryhttp.DefineError(
	"registration_closed", 409, "Registration is closed.",
)

// doc-example:end http-application-errors-member-exists-details

// doc-example:begin translate-domain-errors

// MemberCreateErrors maps the domain failures that need no payload. The answering
// declaration is published with the endpoint, so Errors does not repeat it.
var MemberCreateErrors = foundryhttp.TranslateErrors(
	foundryhttp.AnswerWith(RegistrationClosed, registrationClosed),
)

// doc-example:end translate-domain-errors

// doc-example:begin declare-error-endpoint
var MemberCreate = func() foundryhttp.Endpoint[foundryhttp.NoPath, foundryhttp.NoQuery, CreateMember, MemberCreated] {
	membersCreateRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "members.create", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/members"))
	return foundryhttp.DefineEndpoint(
		membersCreateRoute,
		foundryhttp.EmptyQuery(), CreateMemberBody(), MemberCreatedResponse(201),
		foundryhttp.Errors(MemberExists), MemberCreateErrors,
	)
}()

// doc-example:end declare-error-endpoint

type existingMember struct {
	ID    model.ID[models.User]
	Name  string
	State localization.Status
}

func (*existingMember) Error() string { return "private-member-cause" }

var registrationClosed = errors.New("private-registration-cause")

// The fixture directory has two public sample entries and no external state.
// An application service returns its domain error, independent of HTTP and MCP.
func createMember(name string) (model.ID[models.User], error) {
	id, err := model.ParseID[models.User]("0193fd8c-2075-7000-8000-000000000002")
	if err != nil {
		return id, err
	}
	switch name {
	case "existing":
		return model.ID[models.User]{}, &existingMember{ID: id, Name: "Existing member", State: localization.Ready}
	case "closed":
		return model.ID[models.User]{}, registrationClosed
	default:
		return id, nil
	}
}

// HandleMemberCreate maps the one domain failure that carries public details;
// MemberCreateErrors answers the others.
// Example: MemberCreate.Handle(HandleMemberCreate).
// doc-example:begin map-domain-errors
func HandleMemberCreate(_ context.Context, in foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, CreateMember]) (MemberCreated, error) {
	id, err := createMember(in.Body.Name)
	var existing *existingMember
	if errors.As(err, &existing) {
		// These entries are public. Real handlers check current resource
		// authorization before exposing an existing member's identity or state.
		return MemberCreated{}, MemberExists.New(MemberExistsDetails{ExistingMemberID: existing.ID, Existing: MemberConflictState{Name: existing.Name, State: existing.State}}).WithCause(err)
	}
	return MemberCreated{ID: id}, err
}

// doc-example:end map-domain-errors
