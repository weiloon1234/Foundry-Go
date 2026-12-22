package infrastructure

import (
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	"github.com/weiloon1234/Foundry-Go/redis"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

// BrokerDriver selects a pub/sub broker implementation.
type BrokerDriver string

const (
	// MemoryBroker delivers publications only to subscribers in the same process.
	MemoryBroker BrokerDriver = "memory"
	// RedisBroker publishes through the Redis connection named by BrokerSettings.Redis, or the default Redis
	// connection when it is empty, so subscribers in other processes receive them.
	RedisBroker BrokerDriver = "redis"
)

// BrokerSettings configures a broker driver, optional Redis connection, and pub/sub behavior.
//
//foundry:config
type BrokerSettings struct {
	// Driver selects MemoryBroker (the default) or RedisBroker.
	Driver BrokerDriver
	// Redis names the Redis connection of the redis driver; empty selects the default connection. The memory
	// driver ignores it.
	Redis redis.ConnectionName
	// Config holds the broker limits. An empty Config.Namespace becomes the application namespace with
	// ".pubsub.<connection>" added to its application.
	Config pubsub.Config
}

// DefaultBrokerSettings returns default settings for an in-memory broker.
func DefaultBrokerSettings() BrokerSettings {
	return BrokerSettings{Driver: MemoryBroker, Config: pubsub.DefaultConfig(keyspace.Namespace{})}
}

// Brokers maps pub/sub connection names to broker settings.
type Brokers map[pubsub.ConnectionName]BrokerSettings

// UnmarshalText decodes broker settings, replacing the receiver only on success.
func (m *Brokers) UnmarshalText(data []byte) error {
	schema, err := BrokerSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(pubsub.ConnectionName) BrokerSettings { return DefaultBrokerSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// PubSubSettings configures named pub/sub connections and their default.
type PubSubSettings struct {
	// Default names the connection that Services.Broker returns; it must be a key of a non-empty Connections.
	Default pubsub.ConnectionName
	// Connections holds the named brokers; an empty map disables pub/sub and leaves Services.Brokers nil.
	Connections Brokers
}

// DefaultPubSubSettings returns pub/sub settings selecting the default connection name.
func DefaultPubSubSettings() PubSubSettings { return PubSubSettings{Default: "default"} }

// RealtimeDriver selects a realtime connection implementation.
type RealtimeDriver string

const (
	// LocalRealtime keeps realtime messages inside one process; other processes never see them.
	LocalRealtime RealtimeDriver = "local"
	// RedisRealtime relays realtime messages between processes through the Redis connection named by
	// RealtimeConnectionSettings.Redis, or the default Redis connection when it is empty.
	RedisRealtime RealtimeDriver = "redis"
)

// RealtimeConnectionSettings configures a realtime driver, optional Redis connection, and cluster
// behavior.
//
//foundry:config
type RealtimeConnectionSettings struct {
	// Driver selects LocalRealtime (the default) or RedisRealtime.
	Driver RealtimeDriver
	// Redis names the Redis connection of the redis driver; empty selects the default connection. The local driver
	// ignores it.
	Redis redis.ConnectionName
	// Cluster holds the cross-process limits and is used only by the redis driver. An empty Cluster.Namespace
	// becomes the application namespace with ".realtime.<connection>" added to its application.
	Cluster websocket.ClusterConfig
}

// DefaultRealtimeConnectionSettings returns default settings for a local realtime connection.
func DefaultRealtimeConnectionSettings() RealtimeConnectionSettings {
	return RealtimeConnectionSettings{Driver: LocalRealtime, Cluster: websocket.DefaultClusterConfig(keyspace.Namespace{})}
}

// RealtimeConnections maps realtime connection names to settings.
type RealtimeConnections map[websocket.ConnectionName]RealtimeConnectionSettings

// UnmarshalText decodes realtime connection settings, replacing the receiver only on success.
func (m *RealtimeConnections) UnmarshalText(data []byte) error {
	schema, err := RealtimeConnectionSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(websocket.ConnectionName) RealtimeConnectionSettings { return DefaultRealtimeConnectionSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// RealtimeSettings configures named realtime connections and their default.
type RealtimeSettings struct {
	// Default names the connection that Services.RealtimeConnection returns; it must be a key of a non-empty
	// Connections.
	Default websocket.ConnectionName
	// Connections holds the named realtime connections; an empty map disables them and leaves Services.Realtime
	// nil.
	Connections RealtimeConnections
}

// DefaultRealtimeSettings returns realtime settings selecting the default connection name.
func DefaultRealtimeSettings() RealtimeSettings { return RealtimeSettings{Default: "default"} }
