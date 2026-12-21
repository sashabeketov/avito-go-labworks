package container

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	grpchealth "google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	"github.com/sashabeketov/avito-go-labworks/internal/consumer/tripcommands"
	"github.com/sashabeketov/avito-go-labworks/internal/gateway/push"
	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	grpctransport "github.com/sashabeketov/avito-go-labworks/internal/grpc/transport"
	grpctrip "github.com/sashabeketov/avito-go-labworks/internal/grpc/trip"
	addpositiongrpc "github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/addposition"
	creategrpc "github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/create"
	finishgrpc "github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/finish"
	getgrpc "github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/get"
	listpositionsgrpc "github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/listpositions"
	apphttp "github.com/sashabeketov/avito-go-labworks/internal/http"
	"github.com/sashabeketov/avito-go-labworks/internal/http/health"
	positioncreatehttp "github.com/sashabeketov/avito-go-labworks/internal/http/position/create"
	positionlisthttp "github.com/sashabeketov/avito-go-labworks/internal/http/position/list"
	createhttp "github.com/sashabeketov/avito-go-labworks/internal/http/trip/create"
	finishhttp "github.com/sashabeketov/avito-go-labworks/internal/http/trip/finish"
	gethttp "github.com/sashabeketov/avito-go-labworks/internal/http/trip/get"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/cache"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/clock"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/identity"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/kafka"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/postgres"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/postgres/transaction"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/resilience"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
	"github.com/sashabeketov/avito-go-labworks/internal/readiness"
	commandrepo "github.com/sashabeketov/avito-go-labworks/internal/repository/command"
	positionrepo "github.com/sashabeketov/avito-go-labworks/internal/repository/position"
	triprepo "github.com/sashabeketov/avito-go-labworks/internal/repository/trip"
	positioncreateuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/position/create"
	positionlistuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/position/list"
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/create"
	finishuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/finish"
	getuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/get"
	"github.com/sashabeketov/avito-go-labworks/internal/worker/positions"
)

type App struct {
	Handler          http.Handler
	Logger           *slog.Logger
	GRPC             *grpc.Server
	grpcHealth       *grpchealth.Server
	pool             *pgxpool.Pool
	telemetry        *telemetry.Telemetry
	positions        *positions.Pool
	push             *push.Client
	publisher        *kafka.Publisher
	consumer         *kafka.Consumer
	stopPolling      context.CancelFunc
	stopConsumerWork context.CancelFunc
	kafkaDone        chan struct{}
	stopCache        context.CancelFunc
	cacheDone        chan struct{}
}

func New(ctx context.Context, cfg config.Config) (*App, error) {
	logger := telemetry.NewLogger(cfg.Log.LogLevel)
	sdk, err := telemetry.New(ctx, cfg.Telemetry)
	if err != nil {
		return nil, fmt.Errorf("initialize telemetry: %w", err)
	}
	app := &App{Logger: logger, telemetry: sdk}
	started := false
	defer func() {
		if !started {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.App.ShutdownTimeout)
			defer cancel()
			_ = app.closeResources(closeCtx)
		}
	}()

	pool, err := postgres.CreateNewPool(ctx, cfg.Database, sdk.TracerProvider, sdk.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL: %w", err)
	}
	app.pool = pool

	if err := postgres.RegisterActiveTripsGauge(sdk.Meter("trip-service/trips"), pool, cfg.Database.QueryTimeout); err != nil {
		return nil, fmt.Errorf("initialize active trips gauge: %w", err)
	}

	events, err := telemetry.NewTripEvents(sdk.Meter("trip-service/trips"), logger)
	if err != nil {
		return nil, fmt.Errorf("initialize trip metrics: %w", err)
	}
	tripRepository := triprepo.NewTripRepository(pool, cfg.Database.QueryTimeout)
	positionRepository := positionrepo.New(pool, cfg.Database.QueryTimeout)
	historyRepository := triprepo.NewHistoryRepository(pool, cfg.Database.QueryTimeout)
	txManager := transaction.NewTxManager(pool, cfg.Database.QueryTimeout)
	clock := clock.System{}
	ids := identity.Generator{}

	resilienceMeter := sdk.Meter("trip-service/resilience")
	retry, err := resilience.NewRetry(resilience.RetryConfig{
		MaxAttempts: cfg.Resilience.MaxAttempts, Initial: cfg.Resilience.Initial, Max: cfg.Resilience.Max,
		Multiplier: cfg.Resilience.Multiplier, Jitter: cfg.Resilience.Jitter,
	}, clock, rand.Float64, resilienceMeter)
	if err != nil {
		return nil, fmt.Errorf("initialize retry: %w", err)
	}
	limiter, err := resilience.NewLimiter(cfg.Resilience.RateLimitRPS, cfg.Resilience.RateLimitBurst, clock, resilienceMeter)
	if err != nil {
		return nil, fmt.Errorf("initialize push rate limiter: %w", err)
	}
	breaker, err := resilience.NewBreaker(resilience.BreakerConfig{
		FailureThreshold: cfg.Resilience.FailureThreshold, OpenTimeout: cfg.Resilience.OpenTimeout,
		SuccessThreshold: cfg.Resilience.SuccessThreshold,
	}, clock, resilienceMeter)
	if err != nil {
		return nil, fmt.Errorf("initialize push circuit breaker: %w", err)
	}
	pushClient, err := push.New(cfg.Positions.PushGRPCAddr, cfg.Positions.PushTimeout, sdk, push.Protection{
		Retry: retry, Limiter: limiter, Breaker: breaker, AttemptTimeout: cfg.Resilience.PushAttemptTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize Push Service client: %w", err)
	}
	app.push = pushClient
	meter := sdk.Meter("trip-service/positions")
	scanner, err := positions.NewScanner(tripRepository, positions.ScanConfig{
		Interval: cfg.Positions.CheckInterval, StaleAfter: cfg.Positions.StaleAfter, QueueSize: cfg.Positions.QueueSize,
	}, logger, sdk.Tracer("trip-service/positions"), meter)
	if err != nil {
		return nil, fmt.Errorf("initialize position scanner: %w", err)
	}
	positionPool, err := positions.NewPool(scanner, pushClient, cfg.Positions.Workers, cfg.Positions.PushTimeout, meter)
	if err != nil {
		return nil, fmt.Errorf("initialize position pool: %w", err)
	}

	publisher, err := kafka.NewPublisher(cfg.Broker, sdk, retry, cfg.Resilience.BrokerAttemptTimeout)
	if err != nil {
		return nil, err
	}
	app.publisher = publisher
	tripEvents, err := kafka.NewTripEvents(publisher, events, cfg.Broker.EventsTopic, logger, sdk.Meter("trip-service/kafka"))
	if err != nil {
		return nil, err
	}

	tripCache, err := cache.New(cfg.Cache, tripRepository, clock, sdk.Meter("trip-service/cache"))
	if err != nil {
		return nil, fmt.Errorf("initialize trip cache: %w", err)
	}
	cachedEvents := &cacheEvents{cache: tripCache, metrics: events, completed: tripEvents, positions: positionPool}

	createTrip := createuc.New(tripRepository, historyRepository, txManager, clock, ids, cachedEvents)
	getTrip := getuc.New(tripCache)
	finishTrip := finishuc.New(tripRepository, historyRepository, txManager, clock, cachedEvents)
	createPosition := positioncreateuc.New(positionRepository, txManager, clock, cachedEvents)
	listPositions := positionlistuc.New(tripRepository, positionRepository)
	ready := readiness.CreateReadinessCheckers(postgres.NewPostgresChecker(pool, cfg.Database.PingTimeout))

	handler, err := apphttp.NewRouter(
		createhttp.New(createTrip, logger),
		gethttp.New(getTrip, logger),
		finishhttp.New(finishTrip, logger),
		positioncreatehttp.New(createPosition, logger),
		positionlisthttp.New(listPositions, logger),
		health.New(ready),
		logger, sdk.TracerProvider, sdk.MeterProvider, sdk.Propagator,
	)
	if err != nil {
		return nil, fmt.Errorf("initialize HTTP router: %w", err)
	}
	app.Handler = handler
	grpcOptions, err := grpctransport.ServerOptions(logger, sdk)
	if err != nil {
		return nil, err
	}
	app.GRPC = grpc.NewServer(grpcOptions...)
	tripv1.RegisterTripServiceServer(app.GRPC, grpctrip.New(
		creategrpc.New(createTrip), getgrpc.New(getTrip), finishgrpc.New(finishTrip),
		addpositiongrpc.New(createPosition), listpositionsgrpc.New(listPositions),
	))
	app.grpcHealth = grpchealth.NewServer()
	app.grpcHealth.SetServingStatus(tripv1.TripService_ServiceDesc.ServiceName, healthv1.HealthCheckResponse_SERVING)
	healthv1.RegisterHealthServer(app.GRPC, app.grpcHealth)
	reflection.Register(app.GRPC)

	commandHandler := tripcommands.New(createTrip, commandrepo.New(cfg.Database.QueryTimeout))
	consumer, err := kafka.NewConsumer(cfg.Broker, commandHandler, publisher, logger, sdk)
	if err != nil {
		return nil, err
	}
	app.consumer = consumer
	lag, err := kafka.NewLagMonitor(publisher, cfg.Broker, sdk.Meter("trip-service/kafka"), logger)
	if err != nil {
		return nil, err
	}

	app.positions = positionPool
	positionPool.Start(ctx)
	app.startKafka(ctx, lag)
	app.startCache(ctx, tripCache)
	started = true
	return app, nil
}

func (a *App) startKafka(ctx context.Context, lag *kafka.LagMonitor) {
	ctx = context.WithoutCancel(ctx)
	pollCtx, stopPolling := context.WithCancel(ctx)
	workCtx, stopWork := context.WithCancel(ctx)
	a.stopPolling, a.stopConsumerWork = stopPolling, stopWork
	a.kafkaDone = make(chan struct{})
	go func() {
		defer close(a.kafkaDone)
		lagDone := make(chan struct{})
		go func() {
			defer close(lagDone)
			lag.Run(pollCtx)
		}()
		a.consumer.Run(pollCtx, workCtx)
		<-lagDone
	}()
}

func (a *App) startCache(ctx context.Context, trips *cache.Cache) {
	ctx, a.stopCache = context.WithCancel(context.WithoutCancel(ctx))
	a.cacheDone = make(chan struct{})
	go func() {
		defer close(a.cacheDone)
		trips.Run(ctx)
	}()
}

func (a *App) StopServingGRPC() {
	a.grpcHealth.Shutdown()
}

func (a *App) Close(ctx context.Context) error {
	a.stopPolling()
	a.stopCache()
	defer a.stopConsumerWork()
	stopForcedCancellation := context.AfterFunc(ctx, a.stopConsumerWork)
	defer stopForcedCancellation()

	positionErr := make(chan error, 1)
	go func() {
		positionErr <- a.positions.Shutdown(ctx)
	}()
	<-a.kafkaDone
	<-a.cacheDone
	err := <-positionErr
	if err != nil {
		err = fmt.Errorf("shutdown position pool: %w", err)
	}
	return errors.Join(err, a.closeResources(ctx))
}

func (a *App) closeResources(ctx context.Context) error {
	var err error
	if a.consumer != nil {
		err = errors.Join(err, a.consumer.Close(ctx))
	}
	if a.publisher != nil {
		a.publisher.Close()
	}
	if a.push != nil {
		err = errors.Join(err, a.push.Close())
	}
	if telemetryErr := a.telemetry.Shutdown(ctx); telemetryErr != nil {
		err = errors.Join(err, fmt.Errorf("shutdown telemetry: %w", telemetryErr))
	}
	if a.pool != nil {
		a.pool.Close()
	}
	return err
}
