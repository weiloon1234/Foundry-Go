package http

import (
	"context"
	"errors"
	"fmt"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/validation"
)

func TestTranslateErrorsAnswersOnlyUnclassifiedFailures(t *testing.T) {
	t.Parallel()
	taken := DefineError("pages.slug_taken", 409, "The slug is taken.")
	protected := errors.New("private-protected-cause")
	option := TranslateErrors(
		AnswerWith(NotFound, database.NotFound),
		AnswerWith(taken, database.UniqueViolation, protected),
	)
	deep := error(database.NotFound)
	for range 80 {
		deep = fmt.Errorf("wrapped: %w", deep)
	}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   ErrorCode
	}{
		{"built in", database.NotFound, 404, NotFound},
		{"wrapped", fmt.Errorf("load: %w", database.NotFound), 404, NotFound},
		{"second cause", protected, 409, "pages.slug_taken"},
		{"declared order", errors.Join(database.UniqueViolation, database.NotFound), 404, NotFound},
		{"declared HTTP error wins", errors.Join(Forbidden, database.NotFound), 403, Forbidden},
		{"validation wins", errors.Join(database.NotFound, &validation.Errors{}), 422, ValidationFailed},
		{"cancellation wins", errors.Join(database.NotFound, context.Canceled), 503, Unavailable},
		{"unknown commit", errors.Join(database.CommitUnknown, database.NotFound), 500, InternalError},
		{"committed write", errors.Join(database.AfterCommitFailed, database.NotFound), 500, InternalError},
		{"incomplete inspection", deep, 500, InternalError},
		{"undeclared cause", errors.New("private-other-cause"), 500, InternalError},
	} {
		endpoint := ConfigureEndpoint(errorEndpoint("pages.show", "/pages"), option)
		response := serveErrorEndpoint(t, endpoint.Handle(returnHTTPError(tc.err)))
		if response.Code != tc.status || !strings.Contains(response.Body.String(), `"error_code":"`+string(tc.code)+`"`) || strings.Contains(response.Body.String(), "private-") {
			t.Errorf("%s: %d %s", tc.name, response.Code, response.Body)
		}
	}
	plain := serveErrorEndpoint(t, errorEndpoint("pages.plain", "/pages").Handle(returnHTTPError(database.NotFound)))
	if plain.Code != 500 {
		t.Fatal("an endpoint without the option changed", plain.Code)
	}
}

func serveErrorEndpoint(t *testing.T, registration RouteRegistration) *httptest.ResponseRecorder {
	t.Helper()
	router, err := NewRouter(registration)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(stdhttp.MethodGet, "/pages", nil))
	return response
}

func TestTranslateErrorsCoversOpeningAFileOrStream(t *testing.T) {
	t.Parallel()
	option := TranslateErrors(AnswerWith(NotFound, database.NotFound))
	route := func(id RouteID) Route[NoPath] {
		return DefineRoute(RouteSpec{ID: id, Method: GET, Access: Public}, StaticPath("/pages"))
	}
	missing := fmt.Errorf("load document: %w", database.NotFound)
	download := ConfigureEndpoint(DefineEndpoint(route("pages.file"), EmptyQuery(), EmptyBody(), DownloadResponse("text/plain")), option)
	stream := ConfigureEndpoint(DefineEndpoint(route("pages.stream"), EmptyQuery(), EmptyBody(), StreamResponse("text/plain")), option)
	for name, test := range map[string]struct {
		registration RouteRegistration
		status       int
	}{
		"download": {download.Handle(func(context.Context, Input[NoPath, NoQuery, NoBody]) (Download, error) {
			return DownloadFrom(func(context.Context) (DownloadContent, error) { return DownloadContent{}, missing }), nil
		}), 404},
		"stream": {stream.Handle(func(context.Context, Input[NoPath, NoQuery, NoBody]) (Stream, error) {
			return StreamFrom(func(context.Context) (StreamContent, error) { return StreamContent{}, missing }), nil
		}), 404},
		"invalid content": {download.Handle(func(context.Context, Input[NoPath, NoQuery, NoBody]) (Download, error) {
			return DownloadFrom(func(context.Context) (DownloadContent, error) { return DownloadContent{}, nil }), nil
		}), 500},
	} {
		if response := serveErrorEndpoint(t, test.registration); response.Code != test.status {
			t.Errorf("%s: %d %s", name, response.Code, response.Body)
		}
	}
}

func TestTranslateErrorsPublishesAnswerDeclarationsOnce(t *testing.T) {
	t.Parallel()
	taken := DefineError("pages.slug_taken", 409, "The slug is taken.")
	other := errors.New("other")
	for _, options := range [][]EndpointOption{
		{TranslateErrors(AnswerWith(NotFound, database.NotFound), AnswerWith(taken, database.UniqueViolation), AnswerWith(taken, other))},
		{Errors(taken), TranslateErrors(AnswerWith(NotFound, database.NotFound), AnswerWith(taken, database.UniqueViolation))},
		{TranslateErrors(AnswerWith(NotFound, database.NotFound), AnswerWith(taken, database.UniqueViolation)), Errors(taken)},
	} {
		info, err := InspectEndpoint(ConfigureEndpoint(errorEndpoint("pages.show", "/pages"), options...))
		if err != nil {
			t.Fatal(err)
		}
		if len(info.Errors) != 1 || info.Errors[0].Code != "pages.slug_taken" {
			t.Fatal("published errors", info.Errors)
		}
	}
	conflicting := DefineError("pages.slug_taken", 422, "Different.")
	_, err := InspectEndpoint(ConfigureEndpoint(errorEndpoint("pages.show", "/pages"), Errors(conflicting), TranslateErrors(AnswerWith(taken, other))))
	if !errors.Is(err, fault.Duplicate) {
		t.Fatal("conflicting definitions were accepted", err)
	}
}

func TestTranslateErrorsCoversPreparationButNotAuthorization(t *testing.T) {
	t.Parallel()
	option := TranslateErrors(AnswerWith(NotFound, database.NotFound))
	prepared := PrepareEndpoint(ConfigureEndpoint(errorEndpoint("pages.show", "/pages"), option),
		func(_ context.Context, in Input[NoPath, NoQuery, NoBody]) (NoQuery, NoBody, error) {
			return in.Query, in.Body, database.NotFound
		})
	if response := serveErrorEndpoint(t, prepared.Handle(returnHTTPError(nil))); response.Code != 404 {
		t.Fatal("preparation was not translated", response.Code)
	}
	authorized := AuthorizeEndpoint(ConfigureEndpoint(errorEndpoint("pages.show", "/pages"), option),
		func(context.Context, Input[NoPath, NoQuery, NoBody]) error { return database.NotFound })
	if response := serveErrorEndpoint(t, authorized.Handle(returnHTTPError(nil))); response.Code != 500 {
		t.Fatal("authorization was translated", response.Code)
	}
}

func TestTranslateErrorsRefusals(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause")
	for _, tc := range []struct {
		name    string
		option  EndpointOption
		message string
	}{
		{"empty", TranslateErrors(), "at least one AnswerWith"},
		{"missing answer", TranslateErrors(AnswerWith(nil, cause)), "answer 1 is missing"},
		{"no causes", TranslateErrors(AnswerWith(NotFound)), `answer "not_found" has no causes`},
		{"nil cause", TranslateErrors(AnswerWith(NotFound, cause, nil)), `cause 2 of answer "not_found" is nil`},
		{"repeated cause", TranslateErrors(AnswerWith(NotFound, cause), AnswerWith(Conflict, cause)), `cause 1 of answer "conflict" is already translated`},
		{"repeated across options", TranslateErrors(AnswerWith(Conflict, cause)), `cause 1 of answer "conflict" is already translated`},
		{"server status", TranslateErrors(AnswerWith(Unavailable, cause)), `answer "unavailable" has status 503`},
		{"declared server status", TranslateErrors(AnswerWith(DefineError("pages.down", 500, "Down."), cause)), `answer "pages.down" has status 500`},
		{"unknown code", TranslateErrors(AnswerWith(ErrorCode("pages.unknown"), cause)), "is not a built-in code"},
	} {
		options := []EndpointOption{tc.option}
		if tc.name == "repeated across options" {
			options = append([]EndpointOption{TranslateErrors(AnswerWith(NotFound, cause))}, options...)
		}
		err := ValidateEndpoint(ConfigureEndpoint(errorEndpoint("pages.show", "/pages"), options...))
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
