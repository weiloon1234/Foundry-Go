package limiting

import (
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
)

// doc-example:begin configured-protection-settings
func SharedProtection(settings application.Settings) application.Settings {
	// The settings also need a Redis connection under Services.Redis.
	shared := infrastructure.ProtectionSettings{Driver: infrastructure.RedisProtection}
	settings.Services.RateLimits, settings.Services.Lockouts = shared, shared
	return settings
}

func LocalProtection(settings application.Settings) application.Settings {
	local := infrastructure.ProtectionSettings{Driver: infrastructure.MemoryProtection, Capacity: 10000}
	settings.Services.RateLimits, settings.Services.Lockouts = local, local
	return settings
}

// doc-example:end configured-protection-settings

// doc-example:begin configured-member-quota
func ConfiguredMemberQuota(services application.Services) (ratelimit.Limiter[model.ID[Member]], error) {
	store, err := services.RateLimits()
	if err != nil {
		return ratelimit.Limiter[model.ID[Member]]{}, err
	}
	return MemberRequests.Bind(store)
}

// doc-example:end configured-member-quota

// doc-example:begin configured-member-lockout
var MemberFactors = lockout.Define("member-factors", keyspace.TextKeys[model.ID[Member]](), lockout.DefaultPolicy())

func ConfiguredMemberLockout(services application.Services) (lockout.Throttle[model.ID[Member]], error) {
	store, err := services.Lockouts()
	if err != nil {
		return lockout.Throttle[model.ID[Member]]{}, err
	}
	return MemberFactors.Bind(store)
}

// doc-example:end configured-member-lockout
