package datatable_many

import (
	"context"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/datatable"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/validation"
)

type EmailRow struct {
	ID      model.ID[models.User] `json:"id"`
	Address string                `json:"address"`
}

func EmailTable() datatable.Registration {
	idField := validation.DefineBinding("id", func(row *EmailRow) *model.ID[models.User] { return &row.ID })
	id := expr.Row(expr.Value(models.Users.ID))
	addressField := validation.DefineBinding("address", func(row *EmailRow) *string { return &row.Address })
	address := expr.Trim(expr.Value(models.Users.Email))
	return datatable.Define(datatable.Spec[models.User, EmailRow, struct{}]{
		ID: "probe.datatable_many.email",
		Row: contract.DefineJSON[EmailRow](contract.Schema{Root: "EmailRow", Types: []contract.Type{
			{ID: "EmailRow", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "id", Type: "string", Required: true}, {Name: "address", Type: "string", Required: true}}},
			{ID: "string", Kind: contract.StringKind},
			{ID: "integer", Kind: contract.IntegerKind, Bits: 64, Signed: true},
		}}),
		Columns: []datatable.ColumnRegistration[models.User, EmailRow]{
			datatable.Column(idField, "probe.datatable_many.email.id", expr.AsSelected(id), datatable.SortBy(expr.AsSelected(id))),
			datatable.Column(addressField, "probe.datatable_many.email.address", expr.AsSelected(address), datatable.SortBy(expr.AsSelected(address)), datatable.FilterBy(datatable.Where(foundryhttp.StringQuery[string](), expr.TextFilter(address))), datatable.Searchable(address)),
		},
		Stable:    []expr.ProjectionOrder[models.User]{expr.Asc(expr.Value(models.Users.ID))},
		Authorize: func(context.Context, struct{}, datatable.Action) error { return nil },
		Source: func(context.Context, struct{}) (rows.SelectionSource[models.User], error) {
			return rows.From(models.Users.Query()), nil
		},
	}).Registration()
}

type AgeRow struct {
	UserID model.ID[models.User] `json:"userId"`
	Years  int                   `json:"years"`
}

func AgeTable() datatable.Registration {
	userIDField := validation.DefineBinding("userId", func(row *AgeRow) *model.ID[models.User] { return &row.UserID })
	userID := expr.Row(expr.Value(models.Users.ID))
	yearsField := validation.DefineBinding("years", func(row *AgeRow) *int { return &row.Years })
	years := expr.Row(expr.Value(models.Users.Age))
	return datatable.Define(datatable.Spec[models.User, AgeRow, struct{}]{
		ID: "probe.datatable_many.age",
		Row: contract.DefineJSON[AgeRow](contract.Schema{Root: "AgeRow", Types: []contract.Type{
			{ID: "AgeRow", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "userId", Type: "string", Required: true}, {Name: "years", Type: "integer", Required: true}}},
			{ID: "string", Kind: contract.StringKind},
			{ID: "integer", Kind: contract.IntegerKind, Bits: 64, Signed: true},
		}}),
		Columns: []datatable.ColumnRegistration[models.User, AgeRow]{
			datatable.Column(userIDField, "probe.datatable_many.age.userId", expr.AsSelected(userID), datatable.SortBy(expr.AsSelected(userID))),
			datatable.Column(yearsField, "probe.datatable_many.age.years", expr.AsSelected(years), datatable.SortBy(expr.AsSelected(years))),
		},
		Stable:    []expr.ProjectionOrder[models.User]{expr.Asc(expr.Value(models.Users.ID))},
		Authorize: func(context.Context, struct{}, datatable.Action) error { return nil },
		Source: func(context.Context, struct{}) (rows.SelectionSource[models.User], error) {
			return rows.From(models.Users.Query()), nil
		},
	}).Registration()
}

type ContactRow struct {
	Member  model.ID[models.User] `json:"member"`
	Contact string                `json:"contact"`
	Age     int                   `json:"age"`
}

func ContactTable() datatable.Registration {
	memberField := validation.DefineBinding("member", func(row *ContactRow) *model.ID[models.User] { return &row.Member })
	member := expr.Row(expr.Value(models.Users.ID))
	contactField := validation.DefineBinding("contact", func(row *ContactRow) *string { return &row.Contact })
	contact := expr.Trim(expr.Value(models.Users.Email))
	ageField := validation.DefineBinding("age", func(row *ContactRow) *int { return &row.Age })
	age := expr.Row(expr.Value(models.Users.Age))
	return datatable.Define(datatable.Spec[models.User, ContactRow, struct{}]{
		ID: "probe.datatable_many.contact",
		Row: contract.DefineJSON[ContactRow](contract.Schema{Root: "ContactRow", Types: []contract.Type{
			{ID: "ContactRow", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "member", Type: "string", Required: true}, {Name: "contact", Type: "string", Required: true}, {Name: "age", Type: "integer", Required: true}}},
			{ID: "string", Kind: contract.StringKind},
			{ID: "integer", Kind: contract.IntegerKind, Bits: 64, Signed: true},
		}}),
		Columns: []datatable.ColumnRegistration[models.User, ContactRow]{
			datatable.Column(memberField, "probe.datatable_many.contact.member", expr.AsSelected(member), datatable.SortBy(expr.AsSelected(member))),
			datatable.Column(contactField, "probe.datatable_many.contact.contact", expr.AsSelected(contact), datatable.SortBy(expr.AsSelected(contact)), datatable.FilterBy(datatable.Where(foundryhttp.StringQuery[string](), expr.TextFilter(contact))), datatable.Searchable(contact)),
			datatable.Column(ageField, "probe.datatable_many.contact.age", expr.AsSelected(age), datatable.SortBy(expr.AsSelected(age))),
		},
		Stable:    []expr.ProjectionOrder[models.User]{expr.Asc(expr.Value(models.Users.ID))},
		Authorize: func(context.Context, struct{}, datatable.Action) error { return nil },
		Source: func(context.Context, struct{}) (rows.SelectionSource[models.User], error) {
			return rows.From(models.Users.Query()), nil
		},
	}).Registration()
}

type TotalRow struct {
	OrderID model.ID[models.Order] `json:"orderId"`
	Cents   int64                  `json:"cents"`
}

func TotalTable() datatable.Registration {
	orderIDField := validation.DefineBinding("orderId", func(row *TotalRow) *model.ID[models.Order] { return &row.OrderID })
	orderID := expr.Row(expr.Value(models.Orders.ID))
	centsField := validation.DefineBinding("cents", func(row *TotalRow) *int64 { return &row.Cents })
	cents := expr.Row(expr.Value(models.Orders.TotalCents))
	return datatable.Define(datatable.Spec[models.Order, TotalRow, struct{}]{
		ID: "probe.datatable_many.total",
		Row: contract.DefineJSON[TotalRow](contract.Schema{Root: "TotalRow", Types: []contract.Type{
			{ID: "TotalRow", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "orderId", Type: "string", Required: true}, {Name: "cents", Type: "integer", Required: true}}},
			{ID: "string", Kind: contract.StringKind},
			{ID: "integer", Kind: contract.IntegerKind, Bits: 64, Signed: true},
		}}),
		Columns: []datatable.ColumnRegistration[models.Order, TotalRow]{
			datatable.Column(orderIDField, "probe.datatable_many.total.orderId", expr.AsSelected(orderID), datatable.SortBy(expr.AsSelected(orderID))),
			datatable.Column(centsField, "probe.datatable_many.total.cents", expr.AsSelected(cents), datatable.SortBy(expr.AsSelected(cents))),
		},
		Stable:    []expr.ProjectionOrder[models.Order]{expr.Asc(expr.Value(models.Orders.ID))},
		Authorize: func(context.Context, struct{}, datatable.Action) error { return nil },
		Source: func(context.Context, struct{}) (rows.SelectionSource[models.Order], error) {
			return rows.From(models.Orders.Query()), nil
		},
	}).Registration()
}

type PurchaseRow struct {
	Purchase model.ID[models.Order] `json:"purchase"`
	Buyer    model.ID[models.User]  `json:"buyer"`
	Amount   int64                  `json:"amount"`
}

func PurchaseTable() datatable.Registration {
	purchaseField := validation.DefineBinding("purchase", func(row *PurchaseRow) *model.ID[models.Order] { return &row.Purchase })
	purchase := expr.Row(expr.Value(models.Orders.ID))
	buyerField := validation.DefineBinding("buyer", func(row *PurchaseRow) *model.ID[models.User] { return &row.Buyer })
	buyer := expr.Row(expr.Value(models.Orders.BuyerID))
	amountField := validation.DefineBinding("amount", func(row *PurchaseRow) *int64 { return &row.Amount })
	amount := expr.Row(expr.Value(models.Orders.TotalCents))
	return datatable.Define(datatable.Spec[models.Order, PurchaseRow, struct{}]{
		ID: "probe.datatable_many.purchase",
		Row: contract.DefineJSON[PurchaseRow](contract.Schema{Root: "PurchaseRow", Types: []contract.Type{
			{ID: "PurchaseRow", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "purchase", Type: "string", Required: true}, {Name: "buyer", Type: "string", Required: true}, {Name: "amount", Type: "integer", Required: true}}},
			{ID: "string", Kind: contract.StringKind},
			{ID: "integer", Kind: contract.IntegerKind, Bits: 64, Signed: true},
		}}),
		Columns: []datatable.ColumnRegistration[models.Order, PurchaseRow]{
			datatable.Column(purchaseField, "probe.datatable_many.purchase.purchase", expr.AsSelected(purchase), datatable.SortBy(expr.AsSelected(purchase))),
			datatable.Column(buyerField, "probe.datatable_many.purchase.buyer", expr.AsSelected(buyer), datatable.SortBy(expr.AsSelected(buyer))),
			datatable.Column(amountField, "probe.datatable_many.purchase.amount", expr.AsSelected(amount), datatable.SortBy(expr.AsSelected(amount))),
		},
		Stable:    []expr.ProjectionOrder[models.Order]{expr.Asc(expr.Value(models.Orders.ID))},
		Authorize: func(context.Context, struct{}, datatable.Action) error { return nil },
		Source: func(context.Context, struct{}) (rows.SelectionSource[models.Order], error) {
			return rows.From(models.Orders.Query()), nil
		},
	}).Registration()
}
