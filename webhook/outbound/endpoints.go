package outbound

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	store "github.com/weiloon1234/Foundry-Go/internal/webhookstore"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// EndpointOptions registers one receiver. URL is checked against the service
// client's destination policy before it is stored and again for every send.
// Events are the event types Publish fans out to this endpoint; Send can
// target any active endpoint directly.
type EndpointOptions struct {
	// URL is the address each delivery is sent to with POST, at most 2048 bytes.
	URL string
	// Events holds at most MaxEndpointEvents distinct event types; with none, the
	// endpoint receives only what Send targets at it.
	Events []EventType
}

func (s *Service) validateEndpoint(options EndpointOptions) error {
	if len(options.URL) == 0 || len(options.URL) > maxEndpointURLBytes {
		return invalid()
	}
	if err := s.client.Post(options.URL).Validate(); err != nil {
		return err
	}
	return validEvents(options.Events)
}

// EndpointInfo describes a registered endpoint. It never contains secrets.
type EndpointInfo struct {
	ID        EndpointID
	URL       string
	Events    []EventType
	Active    bool
	CreatedAt temporal.DateTime
}

// Format writes an endpoint label without exposing endpoint data.
func (EndpointInfo) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("webhook endpoint")) }

func endpointInfo(row store.Endpoint) (EndpointInfo, error) {
	events, err := row.Events.Decode()
	if err != nil {
		return EndpointInfo{}, err
	}
	typed := make([]EventType, len(events))
	for i, event := range events {
		typed[i] = EventType(event)
	}
	return EndpointInfo{ID: model.IDFromBytes[Endpoint](row.ID.Bytes()), URL: row.URL, Events: typed, Active: row.Active, CreatedAt: row.CreatedAt}, nil
}
func endpointKey(id EndpointID) model.ID[store.Endpoint] {
	return model.IDFromBytes[store.Endpoint](id.Bytes())
}

// CreateEndpoint registers an active endpoint and returns its first signing
// secret ("whsec_" + base64). The secret is shown once: give it to the
// receiver for verification; only its encrypted form is stored. With an error,
// the endpoint ID and secret are returned only when the error confirms the
// commit.
func (s *Service) CreateEndpoint(ctx context.Context, options EndpointOptions) (EndpointID, secret.String, error) {
	if err := s.Validate(); err != nil {
		return EndpointID{}, secret.String{}, err
	}
	if err := s.validateEndpoint(options); err != nil {
		return EndpointID{}, secret.String{}, err
	}
	events, err := value.NewJSON(eventStrings(options.Events))
	if err != nil {
		return EndpointID{}, secret.String{}, err
	}
	id, err := model.NewIDAt[store.Endpoint](time.Now())
	if err != nil {
		return EndpointID{}, secret.String{}, err
	}
	var created EndpointID
	var signing secret.String
	err = s.calls.Run(ctx, "webhook endpoint registration", func(ctx context.Context) error {
		return s.transaction(ctx, false, func(ctx context.Context, tx *database.Tx) error {
			created = EndpointID{}
			signing = secret.String{}
			// Serialize registrations in this schema so the count sees the previous insert.
			if _, err := tx.Exec(ctx, `SELECT pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended($1, 0))`, "foundry.webhook.outbound.endpoints:"+s.config.Schema); err != nil {
				return err
			}
			count, err := orm.Count(ctx, tx, store.Endpoints.Query())
			if err != nil {
				return err
			}
			if count >= int64(s.config.MaxEndpoints) {
				return safeerror.NewFault(fault.Conflict, "webhook endpoint registry is full")
			}
			now, err := s.now()
			if err != nil {
				return err
			}
			if _, err := orm.Insert(ctx, tx, store.Endpoints.Table, orm.Set(store.Endpoints.ID, id), orm.Set(store.Endpoints.URL, options.URL), orm.Set(store.Endpoints.Events, events), orm.Set(store.Endpoints.Active, true), orm.Set(store.Endpoints.CreatedAt, now), orm.Set(store.Endpoints.UpdatedAt, now)); err != nil {
				return err
			}
			secretValue, err := s.addSecret(ctx, tx, id, now)
			if err != nil {
				return err
			}
			created = model.IDFromBytes[Endpoint](id.Bytes())
			signing = secretValue
			return nil
		})
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return EndpointID{}, secret.String{}, err
	}
	return created, signing, err
}

// UpdateEndpoint replaces an endpoint's URL, subscriptions and active flag.
// An inactive endpoint receives no new deliveries; pending ones fail. With an
// error, the updated endpoint is returned only when the error confirms the
// commit.
func (s *Service) UpdateEndpoint(ctx context.Context, id EndpointID, options EndpointOptions, active bool) (EndpointInfo, error) {
	if err := s.Validate(); err != nil {
		return EndpointInfo{}, err
	}
	if id.IsZero() {
		return EndpointInfo{}, invalid()
	}
	if err := s.validateEndpoint(options); err != nil {
		return EndpointInfo{}, err
	}
	events, err := value.NewJSON(eventStrings(options.Events))
	if err != nil {
		return EndpointInfo{}, err
	}
	var result EndpointInfo
	err = s.calls.Run(ctx, "webhook endpoint update", func(ctx context.Context) error {
		return s.transaction(ctx, false, func(ctx context.Context, tx *database.Tx) error {
			result = EndpointInfo{}
			now, err := s.now()
			if err != nil {
				return err
			}
			row, err := orm.Update(ctx, tx, store.Endpoints.Query(), store.Endpoints.Key(), endpointKey(id), orm.Set(store.Endpoints.URL, options.URL), orm.Set(store.Endpoints.Events, events), orm.Set(store.Endpoints.Active, active), orm.Set(store.Endpoints.UpdatedAt, now))
			if err != nil {
				return err
			}
			result, err = endpointInfo(row)
			return err
		})
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return EndpointInfo{}, err
	}
	return result, err
}

// Endpoint returns one registered endpoint.
func (s *Service) Endpoint(ctx context.Context, id EndpointID) (EndpointInfo, error) {
	if err := s.Validate(); err != nil {
		return EndpointInfo{}, err
	}
	var result EndpointInfo
	err := s.calls.Run(ctx, "webhook endpoint lookup", func(ctx context.Context) error {
		return s.transaction(ctx, true, func(ctx context.Context, tx *database.Tx) error {
			row, err := orm.Require(ctx, tx, store.Endpoints.Query().Where(orm.Eq(store.Endpoints.Key(), endpointKey(id))))
			if err != nil {
				return err
			}
			result, err = endpointInfo(row)
			return err
		})
	})
	return result, err
}

// Endpoints lists registered endpoints in ID order after the given ID.
func (s *Service) Endpoints(ctx context.Context, after EndpointID, limit int) ([]EndpointInfo, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 1000 {
		return nil, invalid()
	}
	var result []EndpointInfo
	err := s.calls.Run(ctx, "webhook endpoint listing", func(ctx context.Context) error {
		return s.transaction(ctx, true, func(ctx context.Context, tx *database.Tx) error {
			f := store.Endpoints
			q := store.Endpoints.Query()
			if !after.IsZero() {
				q = q.Where(orm.UUIDGreater(f.ID, endpointKey(after)))
			}
			rows, err := orm.All(ctx, tx, q.OrderBy(orm.Asc(f.ID)).Limit(limit))
			if err != nil {
				return err
			}
			for _, row := range rows {
				info, err := endpointInfo(row)
				if err != nil {
					return err
				}
				result = append(result, info)
			}
			return nil
		})
	})
	return result, err
}

// RotateSecret adds a new current signing secret and returns it once. Previous
// secrets keep signing, alongside the new one, for Config.SecretGrace, so
// receivers can switch keys without rejecting deliveries.
func (s *Service) RotateSecret(ctx context.Context, id EndpointID) (secret.String, error) {
	if err := s.Validate(); err != nil {
		return secret.String{}, err
	}
	return s.RotateSecretWithGrace(ctx, id, s.config.SecretGrace)
}

// RotateSecretWithGrace is RotateSecret with an explicit overlap. A zero
// grace revokes previous secrets immediately. At most MaxSigningSecrets
// secrets sign at a time. With an error, the new secret is returned only when
// the error confirms the commit.
func (s *Service) RotateSecretWithGrace(ctx context.Context, id EndpointID, grace time.Duration) (secret.String, error) {
	if err := s.Validate(); err != nil {
		return secret.String{}, err
	}
	if id.IsZero() || grace < 0 || grace > MaxSecretGrace {
		return secret.String{}, invalid()
	}
	var signing secret.String
	err := s.calls.Run(ctx, "webhook secret rotation", func(ctx context.Context) error {
		return s.transaction(ctx, false, func(ctx context.Context, tx *database.Tx) error {
			signing = secret.String{}
			if _, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Endpoints.Query()).Where(orm.Eq(store.Endpoints.Key(), endpointKey(id)))); err != nil {
				return err
			}
			now, err := s.now()
			if err != nil {
				return err
			}
			expires, err := temporal.NewDateTime(now.UTC().Add(grace))
			if err != nil {
				return err
			}
			active, err := s.signingSecrets(ctx, tx, endpointKey(id), now)
			if err != nil {
				return err
			}
			if len(active) >= MaxSigningSecrets && grace > 0 {
				return safeerror.NewFault(fault.Conflict, "webhook endpoint has too many signing secrets in rotation")
			}
			for _, row := range active {
				current, present := row.ExpiresAt.Get()
				if !present || current.UTC().After(expires.UTC()) {
					if _, err := orm.Update(ctx, tx, store.Secrets.Query(), store.Secrets.Key(), row.ID, orm.Set(store.Secrets.ExpiresAt, expires)); err != nil {
						return err
					}
				}
			}
			signing, err = s.addSecret(ctx, tx, endpointKey(id), now)
			return err
		})
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return secret.String{}, err
	}
	return signing, err
}

// addSecret generates, encrypts and stores a new current secret.
func (s *Service) addSecret(ctx context.Context, tx *database.Tx, endpoint model.ID[store.Endpoint], now temporal.DateTime) (secret.String, error) {
	material := make([]byte, 32)
	if _, err := rand.Read(material); err != nil {
		return secret.String{}, err
	}
	signing := secret.New("whsec_" + base64.StdEncoding.EncodeToString(material))
	id, err := model.NewIDAt[store.Secret](time.Now())
	if err != nil {
		return secret.String{}, err
	}
	binding, err := secretContext(endpoint, id)
	if err != nil {
		return secret.String{}, err
	}
	sealed, err := s.keys.Encrypt(ctx, binding, signing)
	if err != nil {
		return secret.String{}, err
	}
	_, err = orm.Insert(ctx, tx, store.Secrets.Table, orm.Set(store.Secrets.ID, id), orm.Set(store.Secrets.EndpointID, endpoint), orm.Set(store.Secrets.Ciphertext, sealed.Encoded()), orm.SetNull(store.Secrets.ExpiresAt), orm.Set(store.Secrets.CreatedAt, now))
	if err != nil {
		return secret.String{}, err
	}
	return signing, nil
}

// secretContext binds each envelope to its endpoint and secret record.
func secretContext(endpoint model.ID[store.Endpoint], id model.ID[store.Secret]) (encryption.Context, error) {
	return encryption.NewContext(secretPurpose, secret.New(endpoint.String()+":"+id.String()))
}

// signingSecrets returns unexpired secrets, newest first.
func (s *Service) signingSecrets(ctx context.Context, tx *database.Tx, endpoint model.ID[store.Endpoint], now temporal.DateTime) ([]store.Secret, error) {
	f := store.Secrets
	rows, err := orm.All(ctx, tx, store.Secrets.Query().Where(orm.Eq(f.EndpointID, endpoint), orm.Or(orm.IsNull(f.ExpiresAt), orm.Gt(f.ExpiresAt, now))).OrderBy(orm.Desc(f.CreatedAt), orm.Desc(f.ID)).Limit(MaxSigningSecrets+1))
	if err != nil {
		return nil, err
	}
	if len(rows) > MaxSigningSecrets {
		return nil, safeerror.NewFault(fault.Conflict, "webhook endpoint has too many signing secrets")
	}
	return rows, nil
}

// decryptSecrets opens the signing secrets and returns their HMAC keys.
func (s *Service) decryptSecrets(ctx context.Context, rows []store.Secret) ([][]byte, error) {
	keys := make([][]byte, 0, len(rows))
	for _, row := range rows {
		binding, err := secretContext(row.EndpointID, row.ID)
		if err != nil {
			return nil, err
		}
		sealed, err := encryption.ParseCiphertext(row.Ciphertext)
		if err != nil {
			return nil, err
		}
		plaintext, err := s.keys.Decrypt(ctx, binding, sealed)
		if err != nil {
			return nil, err
		}
		encoded, ok := strings.CutPrefix(plaintext.Reveal(), "whsec_")
		material, err := base64.StdEncoding.DecodeString(encoded)
		if !ok || err != nil || len(material) < 24 || len(material) > 64 {
			return nil, safeerror.NewFault(fault.Invalid, "stored webhook signing secret is malformed")
		}
		keys = append(keys, material)
	}
	if len(keys) == 0 {
		return nil, safeerror.NewFault(fault.Missing, "webhook endpoint has no signing secret")
	}
	return slices.Clip(keys), nil
}
