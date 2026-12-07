package worker

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/7ar-chat/harness/adapters/blobs/s3blobs"
	"github.com/7ar-chat/harness/adapters/store/memstore"
	"github.com/7ar-chat/harness/adapters/store/pgstore"
	"github.com/7ar-chat/harness/adapters/store/pgstore/migrate"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/engine/queue"
	"github.com/7ar-chat/harness/features/artifacts"
	"github.com/7ar-chat/harness/redisinfra"
	"github.com/7ar-chat/harness/sdk"
)

// Wiring says what the harness of a worker is connected to.
type Wiring struct {
	Store   string // postgres | memory | the Go type of a custom store
	Queue   string // redis | memory
	Sandbox string // opensandbox | local | custom | none
}

// built is a harness and what to release when the worker stops.
type built struct {
	h      *harness.Harness
	wiring Wiring
	close  func()
}

// buildHarness is the only place where the worker constructs a harness: everything that depends on
// the harness package (Options, hook registration, how the queue kind is detected) lives in this
// file, so a change of the facade is adapted here alone.
//
// Not standalone: Redis (REDIS_*) is always connected, and Postgres (POSTGRES_*) must be configured
// (POSTGRES_HOST set) unless the caller supplies a Store; the worker then shares its queue, event log
// and store with the processes that Send. Standalone keeps whatever is not supplied in memory.
func buildHarness(ctx context.Context, cfg *config.Config, o Options, m *metrics) (*built, error) {
	rdb := o.Redis
	ho := harness.Options{
		Config: cfg, Store: o.Store, Models: o.Models, Backend: o.Backend,
		RuntimeID: o.RuntimeID, Version: "worker",
		Hooks: []runtimeHook{m},
	}
	var cleanups []func()
	cleanup := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}
	fail := func(err error) (*built, error) { cleanup(); return nil, err }

	if !o.Standalone {
		if rdb == nil {
			rdb = redisinfra.NewClient(cfg)
			cleanups = append(cleanups, func() { _ = rdb.Close() })
			if cfg.PingDBAtStartup {
				if err := rdb.Ping(ctx).Err(); err != nil {
					return fail(fmt.Errorf("connect to Redis: %w", err))
				}
			}
		}
		if ho.Store == nil {
			if _, ok := os.LookupEnv("POSTGRES_HOST"); !ok {
				return fail(errors.New("no shared store: set POSTGRES_HOST (and the other POSTGRES_* settings), or pass -standalone"))
			}
			pool, err := pgstore.NewPool(ctx, cfg.PostgresDSN(), cfg.DBPoolMaxConns, cfg.PingDBAtStartup)
			if err != nil {
				return fail(fmt.Errorf("connect to Postgres: %w", err))
			}
			cleanups = append(cleanups, pool.Close)
			if err := migrate.Run(ctx, pool, cfg.PostgresSchema); err != nil {
				return fail(fmt.Errorf("migrate Postgres: %w", err))
			}
			ho.Store = pgstore.NewPG(pool)
		}
	}
	if rdb != nil || o.Features != nil || o.MCPServers != nil || o.Roles != nil {
		st := ho.Store
		if st == nil { // harness.New defaults to a memory store; the event log and the features have to be over the same one
			st = memstore.New()
			ho.Store = st
		}
		if rdb != nil {
			infra := redisinfra.Infra(rdb, st)
			ho.Infra = &infra
		}
	}
	if cfg.ArtifactsS3Bucket != "" && ho.Store != nil {
		// The same content store as harness-web: a worker that kept to the database would write the artifacts and
		// files of its runs there while the web replicas look in S3 first, and could not read the attachments they
		// stored in S3 (what was stored in the database stays readable through the fallback).
		s3, err := s3blobs.New(s3blobs.Options{Bucket: cfg.ArtifactsS3Bucket, Endpoint: cfg.ArtifactsS3Endpoint, Region: cfg.ArtifactsS3Region,
			AccessKey: cfg.AWSAccessKeyID, SecretKey: cfg.AWSSecretAccessKey, PathStyle: cfg.ArtifactsS3PathStyle, Prefix: cfg.ArtifactsS3Prefix})
		if err != nil {
			return fail(fmt.Errorf("configure the S3 blob store: %w", err))
		}
		if cfg.ArtifactsS3CreateBucket {
			if err := s3.EnsureBucket(ctx); err != nil {
				return fail(err)
			}
		}
		ho.Blobs = artifacts.FallbackBlobs{Primary: s3, Legacy: artifacts.PGBlobs{S: ho.Store}}
	}
	if o.Features != nil {
		fs, release, err := o.Features(ctx, cfg, ho.Store)
		if release != nil {
			cleanups = append(cleanups, release)
		}
		if err != nil {
			return fail(fmt.Errorf("build the features: %w", err))
		}
		ho.Features = fs
	}
	if o.MCPServers != nil {
		src, release, err := o.MCPServers(ctx, cfg, ho.Store)
		if release != nil {
			cleanups = append(cleanups, release)
		}
		if err != nil {
			return fail(fmt.Errorf("build the MCP servers source: %w", err))
		}
		ho.MCPServers = src
	}
	if o.Roles != nil {
		res, release, err := o.Roles(ctx, cfg, ho.Store)
		if release != nil {
			cleanups = append(cleanups, release)
		}
		if err != nil {
			return fail(fmt.Errorf("build the roles resolver: %w", err))
		}
		ho.Roles = res
	}
	h, err := harness.New(ho)
	if err != nil {
		return fail(err)
	}
	// "A run started" has no runtime hook: the agent's run-start hooks are public on the agent.
	h.Agent.Harness.RunStart = append(h.Agent.Harness.RunStart, m)
	return &built{h: h, wiring: describe(h, cfg, o), close: cleanup}, nil
}

// describe names what h is wired to.
func describe(h *harness.Harness, cfg *config.Config, o Options) Wiring {
	w := Wiring{Store: fmt.Sprintf("%T", h.Store), Queue: "redis", Sandbox: "none"}
	switch h.Store.(type) {
	case *memstore.Store:
		w.Store = "memory"
	case *pgstore.PG:
		w.Store = "postgres"
	}
	if _, ok := h.Queue.(*queue.Memory); ok {
		w.Queue = "memory"
	}
	switch {
	case o.Backend != nil:
		w.Sandbox = "custom"
	case cfg.LocalSandbox():
		w.Sandbox = "local"
	case cfg.SandboxEnabled():
		w.Sandbox = cfg.SandboxBackendName()
	}
	return w
}
