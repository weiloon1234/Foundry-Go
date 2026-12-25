package infrastructure

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/cloud/credentials"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/redis"
)

func (p *Plan) namespace(configured keyspace.Namespace, name string) keyspace.Namespace {
	if configured != (keyspace.Namespace{}) {
		return configured
	}
	configured = p.settings.Namespace
	configured.Application += "." + name
	return configured
}

// redisReference resolves the Redis connection that setting selects; an empty
// name selects the default connection.
func (p *Plan) redisReference(setting string, name redis.ConnectionName) (redis.ConnectionName, error) {
	if name == "" {
		name = p.settings.Redis.Default
	}
	if _, ok := p.settings.Redis.Connections[name]; !ok {
		return name, namedservice.Unknown(setting, name, settingPath(SettingsConfigKeys().Redis.Connections))
	}
	return name, nil
}
func (p *Plan) validateSupporting() (err error) {
	s := &p.settings
	// place is the setting that the current check looks at.
	var place string
	defer func() { err = located(place, err) }()
	fields := SettingsConfigKeys()
	for _, err := range []error{
		selection(fields.Mail.Default, fields.Mail.Mailers, s.Mail.Default, s.Mail.Mailers),
		selection(fields.Jobs.Default, fields.Jobs.Connections, s.Jobs.Default, s.Jobs.Connections),
		selection(fields.HTTPClients.Default, fields.HTTPClients.Clients, s.HTTPClients.Default, s.HTTPClients.Clients),
		selection(fields.PubSub.Default, fields.PubSub.Connections, s.PubSub.Default, s.PubSub.Connections),
		selection(fields.Realtime.Default, fields.Realtime.Connections, s.Realtime.Default, s.Realtime.Connections),
	} {
		if err != nil {
			return err
		}
	}
	for _, name := range keys(s.Mail.Mailers) {
		c := s.Mail.Mailers[name]
		place = settingPath(fields.Mail.Mailers) + "." + string(name)
		if err := c.Config.Validate(); err != nil {
			return err
		}
		if err := c.Config.From.Validate(); err != nil {
			return safeerror.NewFault(fault.Invalid, "configured mailer requires a valid sender")
		}
		if c.Driver == SESMail && c.API.Credentials == "" {
			c.API.Credentials = "default"
		}
		adapter, err := p.mailAdapter(c, func(name credentials.Name) (credentials.Provider, error) {
			_, configured := s.Credentials[name]
			if !configured && p.options.credentials[name] == nil {
				return nil, namedservice.Unknown(place+".api.credentials", name, settingPath(fields.Credentials))
			}
			return credentials.ProviderFunc(func(context.Context) (credentials.Value, error) {
				return credentials.Value{}, safeerror.NewFault(fault.Internal, "validation-only credentials")
			}), nil
		})
		if err != nil {
			return err
		}
		if adapter.close != nil {
			if err := adapter.close(context.Background()); err != nil {
				return err
			}
		}
		s.Mail.Mailers[name] = c
	}
	for _, name := range keys(s.HTTPClients.Clients) {
		c := s.HTTPClients.Clients[name]
		place = settingPath(fields.HTTPClients.Clients) + "." + string(name)
		if c.Config.Name != name {
			return safeerror.NewFault(fault.Invalid, "HTTP client name differs from its configured selector")
		}
		if err := c.Config.Validate(); err != nil {
			return err
		}
	}
	for _, name := range keys(s.Jobs.Connections) {
		c := s.Jobs.Connections[name]
		place = settingPath(fields.Jobs.Connections) + "." + string(name)
		c.Dispatch.Namespace = p.namespace(c.Dispatch.Namespace, "jobs."+string(name))
		for _, err := range []error{c.DefaultQueue.Validate(), c.Dispatch.Validate(), c.Queue.Validate()} {
			if err != nil {
				return err
			}
		}
		switch c.Driver {
		case MemoryJobs, SyncJobs:
			if err := c.validateMemory(name); err != nil {
				return err
			}
		case RedisJobs:
			var err error
			c.Redis, err = p.redisReference(place+".redis", c.Redis)
			if err != nil {
				return err
			}
		default:
			return safeerror.NewFault(fault.Invalid, "driver must be memory, redis or sync")
		}
		s.Jobs.Connections[name] = c
	}
	for _, name := range keys(s.PubSub.Connections) {
		c := s.PubSub.Connections[name]
		place = settingPath(fields.PubSub.Connections) + "." + string(name)
		c.Config.Namespace = p.namespace(c.Config.Namespace, "pubsub."+string(name))
		if err := c.Config.Validate(); err != nil {
			return err
		}
		switch c.Driver {
		case MemoryBroker:
		case RedisBroker:
			var err error
			c.Redis, err = p.redisReference(place+".redis", c.Redis)
			if err != nil {
				return err
			}
		default:
			return safeerror.NewFault(fault.Invalid, "driver must be memory or redis")
		}
		s.PubSub.Connections[name] = c
	}
	for _, name := range keys(s.Realtime.Connections) {
		c := s.Realtime.Connections[name]
		place = settingPath(fields.Realtime.Connections) + "." + string(name)
		c.Cluster.Namespace = p.namespace(c.Cluster.Namespace, "realtime."+string(name))
		switch c.Driver {
		case LocalRealtime:
		case RedisRealtime:
			if err := c.Cluster.Validate(); err != nil {
				return err
			}
			var err error
			c.Redis, err = p.redisReference(place+".redis", c.Redis)
			if err != nil {
				return err
			}
		default:
			return safeerror.NewFault(fault.Invalid, "driver must be local or redis")
		}
		s.Realtime.Connections[name] = c
	}
	place = ""
	if s.Coordination.Enabled {
		c := s.Coordination
		place = "services.coordination"
		c.Config.Namespace = p.namespace(c.Config.Namespace, "coordination")
		if err := c.Config.Validate(); err != nil {
			return err
		}
		switch c.Driver {
		case MemoryCoordination:
			if c.MaxEntries < 1 || c.MaxEntries > 1<<20 {
				return safeerror.NewFault(fault.Invalid, "invalid local lease capacity")
			}
		case RedisCoordination:
			var err error
			c.Redis, err = p.redisReference(place+".redis", c.Redis)
			if err != nil {
				return err
			}
		default:
			return safeerror.NewFault(fault.Invalid, "driver must be memory or redis")
		}
		s.Coordination = c
		place = ""
	}
	if err := p.validateProtection("rate_limits", s.RateLimits); err != nil {
		return err
	}
	return p.validateProtection("lockouts", s.Lockouts)
}
