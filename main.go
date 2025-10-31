package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"my-project/domain/model"
	domoauth "my-project/domain/oauth"
	"my-project/domain/repository"
	"my-project/infrastructure/bootstrap"
	"my-project/infrastructure/cache"
	tulushost "my-project/infrastructure/clients/tulustech"
	youtubeclient "my-project/infrastructure/clients/youtube"
	"my-project/infrastructure/configuration"
	"my-project/infrastructure/filecsv"
	"my-project/infrastructure/googlesheet"
	"my-project/infrastructure/logger"
	oauthinfra "my-project/infrastructure/oauth"
	"my-project/infrastructure/persistence"
	"my-project/infrastructure/pubsub"
	"my-project/infrastructure/realtime"
	"my-project/infrastructure/servicebus"
	httpHandler "my-project/interfaces/http"
	"my-project/interfaces/middleware"
	"my-project/server"
	"my-project/usecase"

	"github.com/gin-gonic/gin"

	"golang.org/x/sync/errgroup"
)

var httpServer *http.Server

func recoverPanic() {
	if err := recover(); err != nil {
		logger.GetLogger().WithField("error", err).Error("Application panic recovered")
	}
}

func main() {
	// InitiateGoroutine()
	defer recoverPanic()
	ctx := context.Background()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupt)

	g, ctx := errgroup.WithContext(ctx)

	// Load env from files (non-destructive; OS env still has precedence)
	configuration.LoadEnvFromFile("config.env", ".env")
	// Optionally load Google-specific OAuth variables if present
	configuration.LoadEnvFromFile(".env.google")
	// Log which env files are present to help diagnose prod config loading
	if _, err := os.Stat("config.env"); err == nil {
		logger.GetLogger().Info("Detected config.env in working directory")
	} else {
		logger.GetLogger().Info("config.env not found in working directory")
	}
	if _, err := os.Stat(".env"); err == nil {
		logger.GetLogger().Info("Detected .env in working directory")
	} else {
		logger.GetLogger().Info(".env not found in working directory")
	}
	// configuration.LoadConfig()

	app := configuration.C.App

	mysqlDb, psqlDb, err := InitiateDatabase()
	if err != nil {
		logger.GetLogger().WithField("error", err).Error("Database initialization failed")
	}

	mongoDb, err := persistence.NewMongoDb(
		configuration.C.Database.Mongo.Host,
		configuration.C.Database.Mongo.Port,
		configuration.C.Database.Mongo.User,
		configuration.C.Database.Mongo.Password,
		configuration.C.Database.Mongo.Name,
	)
	if err != nil {
		logger.GetLogger().WithField("error", err).Warn("MongoDB not available - continuing without Mongo features")
		mongoDb = nil
	} else {
		if err := mongoDb.Ping(ctx, nil); err != nil {
			logger.GetLogger().WithField("error", err).Warn("MongoDB ping failed - continuing without Mongo features")
			mongoDb = nil
		} else {
			logger.GetLogger().Info("MongoDB connected successfully")
		}
	}

	// Log DB connectivity safely (avoid nil deref if one side is disabled)
	var psqlPing interface{}
	if psqlDb != nil {
		psqlPing = psqlDb.Ping()
	} else {
		psqlPing = "nil"
	}
	var primaryPing interface{}
	if mysqlDb != nil {
		primaryPing = mysqlDb.Ping()
	} else {
		primaryPing = "nil"
	}
	logger.GetLogger().
		WithField("PrimaryDB", primaryPing).
		WithField("PSQLDb", psqlPing).
		Info("Database connected.")

	pubSubClient, err := pubsub.NewPubSub(ctx, configuration.C.Pubsub.ProjectID)
	if err != nil {
		logger.GetLogger().WithField("error", err).Error("Error while instantiate PubSub")
		pubSubClient = nil // Set to nil for graceful handling
	}

	azServiceBusClient, err := servicebus.NewServiceBus(ctx, configuration.C.ServiceBus.Namespace)
	if err != nil {
		logger.GetLogger().WithField("error", err).Warn("Azure Service Bus not available - continuing without Service Bus features")
		azServiceBusClient = nil
	}
	redisClient, _ := cache.NewCache(
		ctx,
		fmt.Sprintf("%s:%s", configuration.C.RedisClient.Host, configuration.C.RedisClient.Port),
		configuration.C.RedisClient.Username,
		configuration.C.RedisClient.Password,
	)

	testRepository := persistence.NewTestRepository(mongoDb, psqlDb)
	project, err := testRepository.Test(ctx)
	if err != nil {
		logger.GetLogger().WithField("error", err).Error("Error while fetching data")
	}
	logger.GetLogger().WithField("project", project).Info("Test project data retrieved")
	testCache := cache.NewTestCache(redisClient)

	logger.GetLogger().Info("Redis client initialized successfully.")

	tulusTechHost := tulushost.NewTulusHost(configuration.C.TulusTech.Host)

	testPubSub := pubsub.NewTestPubSub(pubSubClient)
	testServiceBus := servicebus.NewTestServiceBus(azServiceBusClient)

	// Repository wiring: use MSSQL in production, otherwise PostgreSQL.
	var userRepository repository.IUser
	if psqlDb == nil { // production/MSSQL path from InitiateDatabase
		userRepository = persistence.NewUserRepositoryMSSQL(mysqlDb)
	} else {
		userRepository = persistence.NewUserRepository(psqlDb)
	}
	userUsecase := usecase.NewUserUsecase(userRepository)
	testUsecase := usecase.NewTestUsecase(tulusTechHost, testPubSub, testServiceBus, testCache)

	// Initialize YouTube components
	youtubeConfig, err := configuration.GetYouTubeConfig()
	if err != nil {
		logger.GetLogger().WithField("error", err).Warn("YouTube configuration not found - YouTube features will be disabled")
		// Continue without YouTube functionality
	}

	if youtubeConfig != nil {
		logger.GetLogger().WithFields(map[string]interface{}{
			"hasAccessToken":  youtubeConfig.AccessToken != "" && youtubeConfig.AccessToken != "your_access_token_here",
			"hasRefreshToken": youtubeConfig.RefreshToken != "" && youtubeConfig.RefreshToken != "your_refresh_token_here",
			"hasAPIKey":       youtubeConfig.APIKey != "" && youtubeConfig.APIKey != "YOUR_YOUTUBE_API_KEY",
			"channelIDSet":    youtubeConfig.ChannelID != "",
			"clientIDSet":     youtubeConfig.ClientID != "" && youtubeConfig.ClientID != "your_client_id_here",
		}).Info("Loaded YouTube configuration state")
	} else {
		logger.GetLogger().Info("YouTube configuration struct is nil (no config file loaded)")
	}

	var youtubeHandler httpHandler.IYouTubeHandler
	var youtubeAuthHandler httpHandler.IYouTubeAuthHandler
	var youtubeAccountCRUDHandler httpHandler.IYouTubeAccountCRUDHandler
	// Centralize YouTube account repo + handler construction via RepoFactory
	boot := bootstrap.BuildYouTubeAccountHandlers(psqlDb, mysqlDb, "", true)
	var ytAccountRepo repository.IYouTubeAccountRepository = boot.Repo
	youtubeAuthHandler = boot.Auth
	youtubeAccountCRUDHandler = boot.CRUD
	var youtubeClient repository.IYouTube // keep reference for share enrichment

	// Respect an explicit switch to force mock-only mode regardless of credentials
	forceMockMode := os.Getenv("YOUTUBE_MODE") == "mock" || os.Getenv("YOUTUBE_MODE") == "disabled" || os.Getenv("YOUTUBE_ENABLED") == "false"
	if forceMockMode {
		logger.GetLogger().WithFields(map[string]interface{}{
			"YOUTUBE_MODE":    os.Getenv("YOUTUBE_MODE"),
			"YOUTUBE_ENABLED": os.Getenv("YOUTUBE_ENABLED"),
		}).Info("Forcing mock-only mode for YouTube: skipping real YouTube client initialization")
	} else if youtubeConfig != nil &&
		((youtubeConfig.AccessToken != "" && youtubeConfig.AccessToken != "your_access_token_here") ||
			(youtubeConfig.APIKey != "" && youtubeConfig.APIKey != "YOUR_YOUTUBE_API_KEY")) {

		logger.GetLogger().Info("Attempting to initialize YouTube client (tokens or API key present)")

		// Convert configuration to YouTube client config
		youtubeClientConfig := &youtubeclient.Config{
			ClientID:     youtubeConfig.ClientID,
			ClientSecret: youtubeConfig.ClientSecret,
			RedirectURL:  youtubeConfig.RedirectURL,
			AccessToken:  youtubeConfig.AccessToken,
			RefreshToken: youtubeConfig.RefreshToken,
			ChannelID:    youtubeConfig.ChannelID,
			APIKey:       youtubeConfig.APIKey,
		}

		// Initialize YouTube client
		youtubeClient, err = youtubeclient.NewYouTubeClient(ctx, youtubeClientConfig)
		if err != nil {
			logger.GetLogger().WithField("error", err).Warn("Failed to initialize YouTube client - YouTube features will be disabled")
		} else {
			// Ensure cache schema and attach cache repository (PSQL or MSSQL)
			var ytCache repository.IYouTubeCache
			if psqlDb != nil {
				if err := persistence.EnsureYouTubeCacheSchema(psqlDb); err != nil {
					logger.GetLogger().WithField("error", err).Error("failed ensuring youtube cache schema")
				}
				ytCache = persistence.NewYouTubeCacheRepository(psqlDb)
			} else if mysqlDb != nil { // MSSQL path
				if err := persistence.EnsureYouTubeCacheSchemaMSSQL(mysqlDb); err != nil {
					logger.GetLogger().WithField("error", err).Error("failed ensuring youtube cache schema (mssql)")
				}
				ytCache = persistence.NewYouTubeCacheRepositoryMSSQL(mysqlDb)
			}
			// Create YouTubeRepository that combines API client and cache
			youtubeRepo := &persistence.YouTubeRepository{
				CacheRepo:        ytCache,
				YouTubeAPIClient: youtubeClient,
			}
			youtubeUC := usecase.NewYouTubeUseCaseWithCache(youtubeRepo, ytCache)
			// Use account-aware handler if repository available
			if ytAccountRepo != nil {
				youtubeHandler = httpHandler.NewYouTubeHandlerWithAccounts(youtubeUC, ytAccountRepo)
			} else {
				youtubeHandler = httpHandler.NewYouTubeHandler(youtubeUC)
			}
			logger.GetLogger().Info("YouTubeRepository initialized successfully with API client and DB cache; registering YouTube routes including PATCH /api/youtube/videos/:videoId")
		}
	} else {
		logger.GetLogger().Info("YouTube API credentials not configured - YouTube features will be disabled (using mock data only; PATCH route will return 501 fallback)")
	}

	// Summarize effective YouTube mode for quick visibility
	effectiveMode := "mock"
	if forceMockMode {
		effectiveMode = "disabled"
	} else if youtubeClient != nil {
		effectiveMode = "live"
	}
	logger.GetLogger().WithFields(map[string]interface{}{
		"effectiveMode": effectiveMode,
		"handlerActive": youtubeHandler != nil,
	}).Info("YouTube initialization summary")

	userHandler := httpHandler.NewUserHandler(userUsecase)
	testHandler := httpHandler.NewTestHandler(testUsecase)

	// Share feature wiring (PostgreSQL or MSSQL)
	var shareHandler httpHandler.IShareHandler
	shareHub := realtime.NewShareHub()
	if psqlDb != nil {
		shareRepo := persistence.NewShareRepository(psqlDb)
		oauthRepo := persistence.NewOAuthTokenRepository(psqlDb)
		if err := persistence.EnsureOAuthTokenSchema(psqlDb); err != nil {
			logger.GetLogger().WithField("error", err).Error("failed ensuring oauth token schema")
		}
		if err := persistence.EnsureShareSchema(psqlDb); err != nil {
			logger.GetLogger().WithField("error", err).Error("failed ensuring share schema (external_ref columns)")
		}
		if len(configuration.C.Share.Platforms) == 0 {
			configuration.C.Share.Platforms = []string{"twitter", "facebook", "whatsapp"}
		}
		if youtubeClient != nil {
			shareUC := usecase.NewShareUsecase(shareRepo, oauthRepo, configuration.C.Share.Platforms, youtubeClient)
			shareUC = shareUC.WithBroadcaster(func(rec *model.VideoShareRecord) { shareHub.BroadcastShareStatus(rec) })
			shareHandler = httpHandler.NewShareHandler(shareUC, configuration.C.Share.Platforms)
		} else {
			shareUC := usecase.NewShareUsecase(shareRepo, oauthRepo, configuration.C.Share.Platforms)
			shareUC = shareUC.WithBroadcaster(func(rec *model.VideoShareRecord) { shareHub.BroadcastShareStatus(rec) })
			shareHandler = httpHandler.NewShareHandler(shareUC, configuration.C.Share.Platforms)
		}
	} else {
		// MSSQL path
		if mysqlDb != nil {
			shareRepo := persistence.NewShareRepositoryMSSQL(mysqlDb)
			oauthRepo := persistence.NewOAuthTokenRepositoryMSSQL(mysqlDb)
			if err := persistence.EnsureOAuthTokenSchemaMSSQL(mysqlDb); err != nil {
				logger.GetLogger().WithField("error", err).Error("failed ensuring oauth token schema (mssql)")
			}
			if err := persistence.EnsureShareSchemaMSSQL(mysqlDb); err != nil {
				logger.GetLogger().WithField("error", err).Error("failed ensuring share schema (mssql)")
			}
			if len(configuration.C.Share.Platforms) == 0 {
				configuration.C.Share.Platforms = []string{"twitter", "facebook", "whatsapp"}
			}
			if youtubeClient != nil {
				shareUC := usecase.NewShareUsecase(shareRepo, oauthRepo, configuration.C.Share.Platforms, youtubeClient)
				shareUC = shareUC.WithBroadcaster(func(rec *model.VideoShareRecord) { shareHub.BroadcastShareStatus(rec) })
				shareHandler = httpHandler.NewShareHandler(shareUC, configuration.C.Share.Platforms)
			} else {
				shareUC := usecase.NewShareUsecase(shareRepo, oauthRepo, configuration.C.Share.Platforms)
				shareUC = shareUC.WithBroadcaster(func(rec *model.VideoShareRecord) { shareHub.BroadcastShareStatus(rec) })
				shareHandler = httpHandler.NewShareHandler(shareUC, configuration.C.Share.Platforms)
			}
		} else {
			logger.GetLogger().Info("No relational DB available for Share feature; disabled")
		}
	}

	// Facebook OAuth handler (uses token repo)
	var facebookOAuthHandler httpHandler.IFacebookOAuthHandler
	// Google OAuth handler (minimal user creation)
	var googleOAuthHandler httpHandler.IGoogleOAuthHandler
	if psqlDb != nil {
		facebookOAuthHandler = httpHandler.NewFacebookOAuthHandler(persistence.NewOAuthTokenRepository(psqlDb))
	} else if mysqlDb != nil {
		facebookOAuthHandler = httpHandler.NewFacebookOAuthHandler(persistence.NewOAuthTokenRepositoryMSSQL(mysqlDb))
	}
	// Instantiate Google handler (only if env vars present)
	googleOAuthHandler = httpHandler.NewGoogleOAuthHandler(userRepository)

	router := server.InitiateRouter(userHandler, testHandler, youtubeHandler, youtubeAuthHandler, youtubeAccountCRUDHandler, userRepository, shareHandler, facebookOAuthHandler, googleOAuthHandler)

	// --- Unified OAuth (Google) registration (feature-gated) ---
	unifiedEnabled := configuration.UnifiedOAuthEnabled()
	flagVal := os.Getenv("OAUTH_UNIFIED_ENABLED")
	logger.GetLogger().WithFields(map[string]interface{}{"OAUTH_UNIFIED_ENABLED": flagVal, "resolved": unifiedEnabled}).Info("Evaluating unified OAuth registration")
	// Raw stdout diagnostics (some users run with log collectors that hide structured logs)
	fmt.Println("[unified-oauth][diag] OAUTH_UNIFIED_ENABLED=", flagVal)
	fmt.Println("[unified-oauth][diag] unified_enabled_resolved=", unifiedEnabled)
	fmt.Println("[unified-oauth][diag] GOOGLE_CLIENT_ID present?", mask(os.Getenv("GOOGLE_CLIENT_ID")))
	fmt.Println("[unified-oauth][diag] GOOGLE_CLIENT_SECRET present?", presence(os.Getenv("GOOGLE_CLIENT_SECRET")))
	fmt.Println("[unified-oauth][diag] OAUTH_REDIRECT_BASE=", os.Getenv("OAUTH_REDIRECT_BASE"))
	fmt.Println("[unified-oauth][diag] OAUTH_STATE_SECRET length=", len(os.Getenv("OAUTH_STATE_SECRET")))
	if unifiedEnabled {
		// Prepare repositories (identity + token) based on active primary DB (Postgres or MSSQL)
		var identityRepo domoauth.IdentityRepository
		var tokenRepo domoauth.TokenRepository
		var identityEnsureErr, tokenEnsureErr error
		fmt.Println("[unified-oauth][diag] starting repository bootstrap. psqlDb != nil?", psqlDb != nil, "mysqlDb != nil?", mysqlDb != nil)
		// Postgres path when psqlDb != nil
		if psqlDb != nil {
			if err := persistence.EnsureUserIdentitiesSchema(psqlDb); err != nil {
				identityEnsureErr = err
				logger.GetLogger().WithField("error", err).Error("failed ensuring user_identities schema (postgres)")
				// Fallback: attempt to create table with FK referencing public."user" (singular) or without FK if that also fails.
				// This addresses error: relation "users" does not exist
				if strings.Contains(err.Error(), "relation \"users\" does not exist") {
					fmt.Println("[unified-oauth][diag] attempting fallback creation of user_identities with FK -> public.user")
					fallbackDDL := `CREATE TABLE IF NOT EXISTS user_identities (
						id SERIAL PRIMARY KEY,
						user_id INT NOT NULL,
						provider VARCHAR(64) NOT NULL,
						provider_user_id VARCHAR(191) NOT NULL,
						email VARCHAR(255),
						raw JSONB,
						created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
						updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
						UNIQUE (provider, provider_user_id),
						UNIQUE (user_id, provider)
					);
					DO $$
					BEGIN
						-- Try add FK to public.user (singular) if exists
						IF EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'user' AND table_schema='public') AND
						   NOT EXISTS (SELECT 1 FROM information_schema.table_constraints WHERE table_name='user_identities' AND constraint_type='FOREIGN KEY') THEN
							ALTER TABLE user_identities ADD CONSTRAINT fk_user_identities_user FOREIGN KEY (user_id) REFERENCES public."user"(id) ON DELETE CASCADE;
						END IF;
					END$$;`
					if _, ferr := psqlDb.Exec(fallbackDDL); ferr != nil {
						fmt.Println("[unified-oauth][diag] fallback with public.user FK failed:", ferr)
						// Last-resort: create without FK (idempotent)
						noFK := `CREATE TABLE IF NOT EXISTS user_identities (
							id SERIAL PRIMARY KEY,
							user_id INT NOT NULL,
							provider VARCHAR(64) NOT NULL,
							provider_user_id VARCHAR(191) NOT NULL,
							email VARCHAR(255),
							raw JSONB,
							created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
							updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
							UNIQUE (provider, provider_user_id),
							UNIQUE (user_id, provider)
						);`
						if _, nferr := psqlDb.Exec(noFK); nferr != nil {
							fmt.Println("[unified-oauth][diag] final fallback user_identities creation failed:", nferr)
						} else {
							fmt.Println("[unified-oauth][diag] final fallback user_identities table created WITHOUT FK")
							identityEnsureErr = nil
							identityRepo = persistence.NewPostgresIdentityRepository(psqlDb)
						}
					} else {
						fmt.Println("[unified-oauth][diag] fallback user_identities table created (FK may have been added if public.user exists)")
						identityEnsureErr = nil
						identityRepo = persistence.NewPostgresIdentityRepository(psqlDb)
					}
				}
			} else {
				// Even if schema exists, ensure all expected columns (migrations for older fallback tables)
				if colErr := persistence.EnsureUserIdentitiesColumns(psqlDb); colErr != nil {
					logger.GetLogger().WithField("error", colErr).Warn("user_identities_column_reconcile_failed")
				}
				identityRepo = persistence.NewPostgresIdentityRepository(psqlDb)
			}
			if err := persistence.EnsureOAuthTokenSchema(psqlDb); err != nil {
				tokenEnsureErr = err
				logger.GetLogger().WithField("error", err).Error("failed ensuring oauth token schema (postgres)")
			} else {
				tokenRepo = persistence.NewOAuthTokenRepository(psqlDb)
			}
		} else if mysqlDb != nil { // MSSQL path (mysqlDb variable actually holds MSSQL in production per existing convention)
			if err := persistence.EnsureUserIdentitiesSchemaMSSQL(mysqlDb); err != nil {
				identityEnsureErr = err
				logger.GetLogger().WithField("error", err).Error("failed ensuring user_identities schema (mssql)")
			} else {
				identityRepo = persistence.NewMSSQLIdentityRepository(mysqlDb)
			}
			if err := persistence.EnsureOAuthTokenSchemaMSSQL(mysqlDb); err != nil {
				tokenEnsureErr = err
				logger.GetLogger().WithField("error", err).Error("failed ensuring oauth token schema (mssql)")
			} else {
				tokenRepo = persistence.NewOAuthTokenRepositoryMSSQL(mysqlDb)
			}
		}
		fmt.Println("[unified-oauth][diag] repo bootstrap results: identityRepoNil=", identityRepo == nil, "tokenRepoNil=", tokenRepo == nil)
		if identityEnsureErr != nil {
			fmt.Println("[unified-oauth][diag] identity schema ensure error:", identityEnsureErr)
		}
		if tokenEnsureErr != nil {
			fmt.Println("[unified-oauth][diag] token schema ensure error:", tokenEnsureErr)
		}
		if identityRepo == nil || tokenRepo == nil {
			logger.GetLogger().Warn("Unified OAuth enabled but required repositories unavailable - skipping handler registration")
			fmt.Println("[unified-oauth][diag] skipping handler registration due to missing repos. See errors above.")
		} else {
			// Adapter(s)
			ga := oauthinfra.NewGoogleAdapter()
			// Derive secrets / TTLs (fallbacks if env unset)
			stateSecret := []byte(os.Getenv("OAUTH_STATE_SECRET"))
			if len(stateSecret) == 0 {
				stateSecret = []byte(configuration.C.App.SecretKey)
			}
			stateTTL := 5 * time.Minute
			jwtTTL := 24 * time.Hour
			// Use extended constructor to allow automatic YouTubeAccount provisioning (ytAccountRepo may be nil in some modes)
			oauthSvc := domoauth.NewOAuthServiceWithYouTube(stateSecret, stateTTL, configuration.C.App.SecretKey, jwtTTL, identityRepo, userRepository, tokenRepo, ytAccountRepo, ga)
			h := httpHandler.NewOAuthHTTPHandler(oauthSvc)
			h.Register(router)
			logger.GetLogger().WithFields(map[string]interface{}{"providers": []string{"google"}, "state_ttl_min": stateTTL.Minutes(), "jwt_ttl_h": jwtTTL.Hours()}).Info("Unified OAuth handler registered")
			fmt.Println("[unified-oauth][diag] handler registered OK (providers=google)")
		}
	} else {
		logger.GetLogger().Info("Unified OAuth handler disabled (OAUTH_UNIFIED_ENABLED != true)")
		fmt.Println("[unified-oauth][diag] handler NOT registered (flag != true)")
	}

	// After registration attempt, enumerate any /auth/oauth routes so we can visually confirm
	fmt.Println("[unified-oauth][diag] enumerating registered /auth/oauth routes:")
	for _, ri := range router.Routes() {
		if strings.HasPrefix(ri.Path, "/auth/oauth") {
			fmt.Println("  ->", ri.Method, ri.Path)
		}
	}

	// SSE endpoint for real-time share status
	if shareHandler != nil {
		// Re-create group with auth middleware so user_id is populated (previous code lacked middleware causing 401)
		api := router.Group("api")
		api.Use(middleware.Auth(userRepository))
		api.GET("/share/stream", func(c *gin.Context) { shareHub.Serve(c) })
	}

	// Background share job processor (simple ticker loop)
	if shareHandler != nil {
		// Recreate repos for job processor scope (based on available DB)
		var shareRepo repository.IShare
		var oauthRepo repository.IOAuthToken
		if psqlDb != nil {
			shareRepo = persistence.NewShareRepository(psqlDb)
			oauthRepo = persistence.NewOAuthTokenRepository(psqlDb)
		} else if mysqlDb != nil {
			shareRepo = persistence.NewShareRepositoryMSSQL(mysqlDb)
			oauthRepo = persistence.NewOAuthTokenRepositoryMSSQL(mysqlDb)
		}
		g.Go(func() error {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					procCtx, cancelProc := context.WithTimeout(ctx, 5*time.Second)
					_ = usecase.ProcessShareJobs(procCtx, shareRepo, oauthRepo, youtubeClient, 10, func(rec *model.VideoShareRecord) {
						shareHub.BroadcastShareStatus(rec)
					})
					cancelProc()
				}
			}
		})
	}

	// Periodic cleanup for Google OAuth state map (best effort, if handler active)
	if googleOAuthHandler != nil {
		g.Go(func() error {
			ticker := time.NewTicker(5 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					httpHandler.CleanupExpiredGoogleStates()
				}
			}
		})
	}

	if err != nil {
		logger.GetLogger().WithField("error", err).Error("Error while StartSubscription")
	}

	// Comment out Test() function to prevent Google Sheets OAuth blocking
	// Test()

	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, os.Interrupt)
	defer func() {
		signal.Stop(signalChan)
		cancel()
	}()

	port := app.Port
	logger.GetLogger().WithFields(map[string]interface{}{"port": port, "tls": app.TLSEnabled}).Info("Starting application")
	g.Go(func() error {
		httpServer = &http.Server{
			Addr:         fmt.Sprintf(":%d", port),
			Handler:      router,
			ReadTimeout:  0,
			WriteTimeout: 0,
		}
		// Keep reference for graceful shutdown
		// (re-use package-level httpServer variable if needed elsewhere)
		if app.TLSEnabled {
			cert := app.TLSCertFile
			key := app.TLSKeyFile
			if cert == "" || key == "" {
				logger.GetLogger().Error("TLS enabled but cert or key path empty; falling back to HTTP")
				if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
					return err
				}
			} else {
				logger.GetLogger().WithFields(map[string]interface{}{"cert": cert, "key": key}).Info("Serving HTTPS")
				if err := httpServer.ListenAndServeTLS(cert, key); !errors.Is(err, http.ErrServerClosed) {
					return err
				}
			}
		} else {
			if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
		}
		return nil
	})

	select {
	case <-interrupt:
		logger.GetLogger().Info("Application shutdown requested")
		os.Exit(1)
	case <-ctx.Done():
		break
	}

	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if httpServer != nil {
		_ = httpServer.Shutdown(shutdownCtx)
	}

	err = g.Wait()
	if err != nil {
		logger.GetLogger().WithField("error", err).Error("Server returned an error")
		os.Exit(2)
	}
}

func InitiateDatabase() (*sql.DB, *sql.DB, error) {
	// Contract: return (primaryDB, psqlDB). In production, primaryDB = MSSQL and psqlDB may be nil.
	// Locally, primaryDB = MySQL native (existing) and psqlDB = PostgreSQL.
	env := os.Getenv("ENV")
	// Allow overriding vendor explicitly for local/dev
	// DB_VENDOR options:
	//  - mssql      -> connect to MSSQL only (primaryDB)
	//  - postgres   -> connect to PostgreSQL only (psqlDb)
	//  - pgsql      -> alias for postgres
	//  - postgresql -> alias for postgres
	if v := os.Getenv("DB_VENDOR"); v == "mssql" {
		mssql, err := persistence.NewMSSQLDB()
		if err != nil {
			logger.GetLogger().WithField("error", err).Error("Cannot connect to MSSQL (DB_VENDOR=mssql)")
			return nil, nil, err
		}
		return mssql, nil, nil
	} else if v := os.Getenv("DB_VENDOR"); v == "postgres" || v == "pgsql" || v == "postgresql" {
		// Postgres-only mode for local dev without requiring MySQL
		postgres, err := persistence.NewPostgreSQLDB()
		if err != nil {
			logger.GetLogger().WithField("error", err).Error("Cannot connect to PostgreSQL (DB_VENDOR=postgres)")
			return nil, nil, err
		}
		// primaryDB left nil; callers that check psqlDb will pick Postgres repos
		return nil, postgres, nil
	}
	if env == "production" || env == "prod" {
		mssql, err := persistence.NewMSSQLDB()
		if err != nil {
			logger.GetLogger().WithField("error", err).Error("Cannot connect to MSSQL (production)")
			return nil, nil, err
		}
		// In production we don’t require local PostgreSQL; repositories that need Postgres-only features should be adjusted by caller.
		return mssql, nil, nil
	}

	// Default/local: keep current behavior (MySQL native + PostgreSQL)
	db, err := persistence.NewNativeDb()
	if err != nil {
		logger.GetLogger().WithField("error", err).Error("Cannot connect to the local database")
		return nil, nil, err
	}
	postgres, err := persistence.NewPostgreSQLDB()
	if err != nil {
		return nil, nil, err
	}
	return db, postgres, nil
}

func InitiateGoroutine() {
	logger.GetLogger().Info("Initializing goroutines")

	for i := 0; i < 10; i++ {
		go func(id int) {
			logger.GetLogger().WithField("goroutine_id", id).Debug("Goroutine started")
		}(i)
	}
}

func Test() {
	file, err := filecsv.NewFile("cover.txt")
	if err != nil {
		logger.GetLogger().WithField("error", err).Error("Error while loading file")
	}

	validateCsv := filecsv.NewValidateCsv(file)
	logger.GetLogger().WithField("validateCsv", validateCsv).Info("Validate CSV initialized")

	googleSheet, err := googlesheet.NewGoogleSheet()
	if err != nil {
		logger.GetLogger().WithField("error", err).Error("Error while loading Google Sheet")
	}

	logger.GetLogger().WithField("googleSheet", googleSheet).Info("Google sheet initialized")
}

// presence returns true if the value is non-empty
func presence(v string) bool { return v != "" }

// mask returns masked indicator preserving only first 4 chars (if length>8) to avoid leaking secrets in stdout diagnostics
func mask(v string) string {
	if v == "" {
		return "<empty>"
	}
	if len(v) <= 8 {
		return "<set>"
	}
	return v[:4] + "***" + fmt.Sprintf("(%d chars)", len(v))
}
