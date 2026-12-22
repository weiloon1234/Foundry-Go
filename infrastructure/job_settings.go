package infrastructure

import (
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/redis"
)

// JobDriver selects a job transport implementation.
type JobDriver string

const (
	// MemoryJobs keeps the queue in process memory: only a worker in the same process runs the jobs, and they are
	// lost when the process exits.
	MemoryJobs JobDriver = "memory"
	// RedisJobs keeps the queue in the Redis connection named by JobConnectionSettings.Redis, or the
	// default Redis connection when it is empty, so workers in other processes can run the jobs.
	RedisJobs JobDriver = "redis"
	// SyncJobs runs each dispatched job inline in the dispatching caller
	// (jobs/inline). Like memory it is process-local and non-durable.
	SyncJobs JobDriver = "sync"
)

// JobConnectionSettings configures one named job connection. The memory
// driver is process-local: a job dispatched by a process that runs no worker
// kernel (for example an HTTP replica) is never executed and is lost when that
// process exits. Outside the local, development, dev, test and testing
// environments the memory and sync drivers therefore require AllowMemory;
// production deployments should use the redis driver.
//
//foundry:config
type JobConnectionSettings struct {
	// Driver selects MemoryJobs (the default), RedisJobs or SyncJobs.
	Driver JobDriver
	// Redis names the Redis connection of the redis driver; empty selects the default connection. Other drivers
	// ignore it.
	Redis redis.ConnectionName
	// AllowMemory permits the memory or sync driver outside the local, development, dev, test and testing
	// environments, judged by Dispatch.Namespace.Environment. The redis driver ignores it.
	AllowMemory bool
	// DefaultQueue (default "default") receives a dispatch bound with Definition.On whose options set no queue,
	// also when the definition's Policy names one. Plan.Worker subscribes to it when its config lists no queue.
	DefaultQueue jobs.Queue
	// Dispatch sets the job namespace and the concurrent dispatch limit. An empty Namespace becomes the
	// application namespace with ".jobs.<connection>" added to its application.
	Dispatch jobs.DispatchConfig
	// Queue bounds the unfinished and the finished jobs the backend retains, and how long finished ones are kept.
	Queue jobs.QueueConfig
}

// DefaultJobConnectionSettings returns default settings for an in-memory job connection and
// default queue.
func DefaultJobConnectionSettings() JobConnectionSettings {
	return JobConnectionSettings{Driver: MemoryJobs, DefaultQueue: "default", Dispatch: jobs.DefaultDispatchConfig(keyspace.Namespace{}), Queue: jobs.DefaultQueueConfig()}
}

// JobConnections maps job connection names to settings.
type JobConnections map[jobs.ConnectionName]JobConnectionSettings

// UnmarshalText decodes job connection settings, replacing the receiver only on success.
func (m *JobConnections) UnmarshalText(data []byte) error {
	schema, err := JobConnectionSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(jobs.ConnectionName) JobConnectionSettings { return DefaultJobConnectionSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// JobsSettings configures named job connections and their default.
type JobsSettings struct {
	// Default names the connection that Services.JobConnection returns; it must be a key of a non-empty
	// Connections.
	Default jobs.ConnectionName
	// Connections holds the named job connections; an empty map disables jobs and leaves Services.Jobs nil.
	Connections JobConnections
}

// DefaultJobsSettings returns job settings selecting the default connection name.
func DefaultJobsSettings() JobsSettings { return JobsSettings{Default: "default"} }

// localEnvironment reports whether a namespace environment is a developer or
// test environment where process-local job storage is an intentional choice.
func localEnvironment(environment string) bool {
	switch environment {
	case "local", "development", "dev", "test", "testing":
		return true
	}
	return false
}

// validateMemory rejects the process-local memory driver outside local/test
// environments unless the connection explicitly opts in.
func (s JobConnectionSettings) validateMemory(name jobs.ConnectionName) error {
	if s.Driver != MemoryJobs && s.Driver != SyncJobs || s.AllowMemory || localEnvironment(s.Dispatch.Namespace.Environment) {
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "job connection "+string(name)+" uses a process-local "+string(s.Driver)+" driver outside a local or test environment; its jobs are not durable and can be lost. Configure the redis driver, or set allow_memory = true on this connection to opt in")
}
