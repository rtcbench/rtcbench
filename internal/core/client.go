package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/rtcbench/rtcbench/pkg/ivf"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
	"github.com/rtcbench/rtcbench/pkg/viewer"
	"github.com/rtcbench/rtcbench/pkg/vp9_stats"
)

type UserRole string

const (
	Viewer UserRole = "viewer"
	Sender UserRole = "sender"
	// Both is a mixed-role participant that simultaneously publishes its own
	// video (like Sender) and subscribes to every other participant (like
	// Viewer), i.e. a full conference participant
	// Plugins without mixed-role support return ErrUnsupportedRole
	Both UserRole = "both"
)

var (
	ErrUnsupportedRole       = errors.New("unsupported role")
	ErrUnsupportedCapability = errors.New("unsupported capability")
	ErrCannotJoinRoom        = errors.New("cannot join room")
	ErrConnectionNotJoined   = errors.New("connection not joined")
	ErrUnknownPlugin         = errors.New("unknown plugin")
	ErrPluginSetup           = errors.New("plugin setup failed")
	ErrUnknownScenario       = errors.New("unknown scenario")
	ErrConnectionExists      = errors.New("connection already exists")
	ErrUserExists            = errors.New("user already exists")
	ErrUserClosed            = errors.New("user is closed")
	ErrMissingRoomID         = errors.New("missing room id")
	ErrImpairmentUnsupported = errors.New("plugin does not support network impairment")
)

type Plugin interface {
	Setup(ctx context.Context, e PluginEnv) error
	Shutdown(ctx context.Context) error
	NewParticipant(ctx context.Context, cfg *UserConfig) (Participant, error)
}

type PluginEnv interface {
	Config() *Config
	LogRegistry() *log.Registry
	StatsConsumers() []func(vp9_stats.Period, vp9_stats.VideoQualitySample)
	ImpairmentRouter() *pionutil.ImpairmentRouter
	ObserveReceiverRTT(userID string, rtt time.Duration)
}

// StatsPipeline encapsulates the viewer manager and stats publisher that every
// plugin creates identically in Setup(). Use NewStatsPipeline in Setup and
// call Stop in Shutdown.
type StatsPipeline struct {
	ViewerManager *viewer.Manager
	Publisher     *vp9_stats.Publisher
}

// NewStatsPipeline builds the stats channel, viewer manager, publisher, default
// log subscriber, and external consumers. It starts the publisher goroutine.
func NewStatsPipeline(e PluginEnv) *StatsPipeline {
	input := make(chan vp9_stats.VideoQualitySample, e.Config().Spec.Conference.StatsInputChanSize)
	statsLog := e.LogRegistry().NewLogger("video_stats", "")
	vm := viewer.NewManager(input, statsLog)
	pub := vp9_stats.NewPublisher(input)
	pub.AddSubscriber(func(period vp9_stats.Period, sample vp9_stats.VideoQualitySample) {
		statsLog.Infof("bitrate=%s,period=%s,sample=%s", sample.Mbps(), period.String(), sample.String())
	})
	for _, consumer := range e.StatsConsumers() {
		pub.AddSubscriber(consumer)
	}
	go pub.Run()
	return &StatsPipeline{ViewerManager: vm, Publisher: pub}
}

// Stop shuts down the viewer manager and publisher in the correct order.
func (sp *StatsPipeline) Stop() {
	if sp.ViewerManager != nil {
		sp.ViewerManager.StopAll()
	}
	if sp.Publisher != nil {
		sp.Publisher.Stop()
	}
}

// SetupPacketCaptureDir creates a timestamped directory for packet captures
// under the configured base directory. Returns the path, or empty string if
// packet capture is disabled.
func SetupPacketCaptureDir(cfg PacketCaptureConfig) (string, error) {
	if !cfg.Enabled {
		return "", nil
	}
	ts := time.Now().UTC().Format("2006-01-02T15-04-05Z")
	dir := filepath.Join(cfg.Directory, ts)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("packet capture directory: %w", err)
	}
	return dir, nil
}

// LoadCamerasFromConfig loads IVF camera files when senders are configured.
// Returns nil when perRoom is 0.
func LoadCamerasFromConfig(cfg CameraConfig) (*ivf.Cameras, error) {
	if cfg.PerRoom <= 0 {
		return nil, nil
	}
	return ivf.NewCameras(cfg.Directory, cfg.InMemory)
}

type PluginFactory func() Plugin

type PluginRegistry map[string]PluginFactory

type ScenarioFactory func() Scenario

type ScenarioRegistry map[string]ScenarioFactory

type pluginEnv struct {
	client         *Client
	config         *Config
	logRegistry    *log.Registry
	statsConsumers []func(vp9_stats.Period, vp9_stats.VideoQualitySample)
	rttConsumers   []func(userID string, rtt time.Duration)
}

func (e *pluginEnv) Config() *Config {
	return e.config
}

func (e *pluginEnv) LogRegistry() *log.Registry {
	return e.logRegistry
}

func (e *pluginEnv) StatsConsumers() []func(vp9_stats.Period, vp9_stats.VideoQualitySample) {
	return e.statsConsumers
}

func (e *pluginEnv) ImpairmentRouter() *pionutil.ImpairmentRouter {
	if e.client == nil {
		return nil
	}
	return e.client.impairmentRouter
}

func (e *pluginEnv) ObserveReceiverRTT(userID string, rtt time.Duration) {
	if e.client == nil {
		return
	}
	e.client.metrics.ObserveReceiverRTT(userID, rtt)
	for _, fn := range e.rttConsumers {
		fn(userID, rtt)
	}
}

type Client struct {
	mu               sync.Mutex
	env              *pluginEnv
	registry         PluginRegistry
	scenarios        ScenarioRegistry
	plugins          map[string]Plugin
	users            map[string]*User
	metrics          *runMetricsCollector
	activeScenario   string
	log              *log.Logger
	impairmentOnce   sync.Once
	impairmentErr    error
	impairmentRouter *pionutil.ImpairmentRouter
	impairmentDone   chan struct{}
	impairmentStop   sync.Once
	nextUserIndex    int64
}

func NewClient(config *Config, logRegistry *log.Registry) *Client {
	client := &Client{
		env: &pluginEnv{
			client:      nil,
			config:      config,
			logRegistry: logRegistry,
		},
		registry:  make(PluginRegistry),
		scenarios: make(ScenarioRegistry),
		plugins:   make(map[string]Plugin),
		users:     make(map[string]*User),
		metrics:   newRunMetricsCollector(),
		log:       logRegistry.NewLogger("general", ""),
	}
	client.env.client = client
	client.env.statsConsumers = append(client.env.statsConsumers, client.receiverStatsConsumer)
	client.RegisterScenario(DefaultScenarioID, func() Scenario { return DefaultScenario{} })
	client.RegisterScenario(ChurnScenarioID, func() Scenario { return ChurnScenario{} })
	return client
}

func (c *Client) receiverStatsConsumer(_ vp9_stats.Period, sample vp9_stats.VideoQualitySample) {
	if sample.Nickname == "" {
		return
	}
	c.metrics.ObserveReceiverSample(sample.Nickname, sample)
}

func (c *Client) AddStatsConsumer(fn func(vp9_stats.Period, vp9_stats.VideoQualitySample)) {
	c.env.statsConsumers = append(c.env.statsConsumers, fn)
}

func (c *Client) AddRTTConsumer(fn func(userID string, rtt time.Duration)) {
	c.env.rttConsumers = append(c.env.rttConsumers, fn)
}

func (c *Client) RegisterPlugin(pluginID string, factory PluginFactory) {
	c.registry[pluginID] = factory
}

func (c *Client) RegisterScenario(scenarioID string, factory ScenarioFactory) {
	c.scenarios[scenarioID] = factory
}

func (c *Client) RunScenario(ctx context.Context, scenarioID string) error {
	factory, exists := c.scenarios[scenarioID]
	if !exists {
		return ErrUnknownScenario
	}
	previousScenario := c.setActiveScenario(scenarioID)
	defer c.setActiveScenario(previousScenario)
	return factory().Run(ctx, &scenarioEnv{
		config: c.env.config,
		client: c,
		log:    c.log,
	})
}

func (c *Client) SetupPlugin(ctx context.Context, pluginID string) error {
	c.mu.Lock()
	if _, exists := c.plugins[pluginID]; exists {
		c.mu.Unlock()
		return nil
	}
	factory, exists := c.registry[pluginID]
	if !exists {
		c.mu.Unlock()
		return ErrUnknownPlugin
	}
	plugin := factory()
	c.mu.Unlock()

	if err := c.ensureImpairmentRouter(); err != nil {
		return fmt.Errorf("%w: %w", ErrPluginSetup, err)
	}

	if err := plugin.Setup(ctx, c.env); err != nil {
		return fmt.Errorf("%w: %w", ErrPluginSetup, err)
	}

	c.mu.Lock()
	if _, exists := c.plugins[pluginID]; exists {
		c.mu.Unlock()
		_ = plugin.Shutdown(ctx)
		return nil
	}
	c.plugins[pluginID] = plugin
	c.mu.Unlock()
	return nil
}

func (c *Client) CreateUser(_ context.Context, cfg *UserConfig) (*User, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.users[cfg.UserID]; exists {
		return nil, ErrUserExists
	}

	index := c.nextUserIndex
	c.nextUserIndex++

	if c.env.config.Spec.Network.Impairment != nil && cfg.ImpairmentProfile == nil {
		cfg.ImpairmentProfile = resolveImpairmentProfile(
			c.env.config.Spec.Network.Impairment, cfg, index,
		)
	}

	user := &User{
		client:        c,
		id:            cfg.UserID,
		role:          cfg.Role,
		impairment:    cfg.ImpairmentProfile,
		connections:   make(map[connectionKey]*connection),
		log:           c.env.logRegistry.NewLogger("general", "["+cfg.UserID+"]"),
		defaultPlugin: c.env.config.Spec.Plugin,
	}
	c.users[cfg.UserID] = user

	if cfg.Role == Viewer || cfg.Role == Both {
		profileLabel := "none"
		if cfg.ImpairmentProfile != nil {
			profileLabel = cfg.ImpairmentProfile.Name
		}
		scenarioLabel := c.activeScenario
		if scenarioLabel == "" {
			scenarioLabel = c.env.config.Spec.Scenario
		}
		if scenarioLabel == "" {
			scenarioLabel = manualScenarioLabel
		}
		c.metrics.RegisterReceiver(cfg.UserID, c.env.config.Spec.Plugin, scenarioLabel, profileLabel)
	}

	return user, nil
}

func (c *Client) ensureImpairmentRouter() error {
	c.impairmentOnce.Do(func() {
		if c.env.config.Spec.Network.Impairment == nil {
			return
		}
		router, err := pionutil.NewImpairmentRouter(
			c.env.config.Spec.Network.ServerIP,
			c.env.config.Spec.Network.ServerPort,
		)
		if err != nil {
			c.impairmentErr = err
			return
		}
		if err := router.Start(); err != nil {
			c.impairmentErr = fmt.Errorf("impairment router start: %w", err)
			return
		}
		c.impairmentRouter = router
		c.log.Infof("impairment router started for %s with %d scheduled steps", c.env.config.Spec.Network.ServerIP, len(c.env.config.Spec.Network.Impairment.Schedule))
		if steps := c.env.config.Spec.Network.Impairment.Schedule; len(steps) > 0 {
			c.impairmentDone = make(chan struct{})
			go c.runImpairmentSchedule(router, steps, time.Now())
		}
	})
	return c.impairmentErr
}

func (c *Client) runImpairmentSchedule(router *pionutil.ImpairmentRouter, steps []ImpairmentStep, start time.Time) {
	for _, step := range steps {
		timer := time.NewTimer(time.Until(start.Add(step.After)))
		select {
		case <-c.impairmentDone:
			timer.Stop()
			return
		case <-timer.C:
		}
		c.mu.Lock()
		profile := c.env.config.Spec.Network.Impairment.Profiles[step.Profile]
		step.apply(profile)
		updated := pionImpairmentProfile(profile)
		c.mu.Unlock()
		if err := router.UpdateProfile(step.Profile, updated); err != nil {
			c.log.Errorf("impairment schedule at %s: %v", step.After, err)
			continue
		}
		c.log.Infof("impairment schedule at %s: profile=%s bandwidth=%d bps latency=%s jitter=%s loss=%d%%",
			step.After, step.Profile, updated.BandwidthBps, updated.BaseLatency, updated.JitterStddev, updated.LossPercent)
	}
}

func pionImpairmentProfile(p *ImpairmentProfile) *pionutil.ImpairmentProfile {
	return &pionutil.ImpairmentProfile{
		Name:         p.Name,
		BandwidthBps: p.BandwidthBps,
		BurstBytes:   p.BurstBytes,
		QueueLatency: p.QueueLatency,
		BaseLatency:  p.BaseLatency,
		JitterStddev: p.JitterStddev,
		LossPercent:  p.LossPercent,
		Seed:         p.Seed,
	}
}

func resolveImpairmentProfile(cfg *ImpairmentConfig, uc *UserConfig, index int64) *ImpairmentProfile {
	for _, a := range cfg.Assignments {
		if assignmentMatches(a.Match, uc, index) {
			return cfg.Profiles[a.Profile]
		}
	}
	return cfg.Profiles[cfg.Default]
}

func assignmentMatches(sel AssignmentSelector, uc *UserConfig, index int64) bool {
	if sel.Role != "" && sel.Role != string(uc.Role) {
		return false
	}
	if sel.UserIDPattern != "" {
		if ok, _ := path.Match(sel.UserIDPattern, uc.UserID); !ok {
			return false
		}
	}
	if sel.UserIndexMin != nil && index < int64(*sel.UserIndexMin) {
		return false
	}
	if sel.UserIndexMax != nil && index > int64(*sel.UserIndexMax) {
		return false
	}
	return true
}

func (c *Client) GetUser(userID string) *User {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.users[userID]
}

func (c *Client) MetricsSnapshot() RunMetricsSnapshot {
	return c.metrics.Snapshot()
}

func (c *Client) MetricsSummary() RunMetricsSummary {
	return c.MetricsSnapshot().Summary()
}

func (c *Client) removeUser(userID string) {
	c.mu.Lock()
	delete(c.users, userID)
	c.mu.Unlock()
	c.metrics.UnregisterReceiver(userID)
}

func (c *Client) currentScenarioLabel() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.activeScenario != "" {
		return c.activeScenario
	}
	if c.env != nil && c.env.config != nil && c.env.config.Spec.Scenario != "" {
		return c.env.config.Spec.Scenario
	}
	return manualScenarioLabel
}

func (c *Client) setActiveScenario(scenarioID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	previous := c.activeScenario
	c.activeScenario = scenarioID
	return previous
}

func (c *Client) Shutdown(ctx context.Context) error {
	return c.ShutdownAll(ctx)
}

func (c *Client) ShutdownAll(ctx context.Context) error {
	c.mu.Lock()
	users := make([]*User, 0, len(c.users))
	for _, user := range c.users {
		users = append(users, user)
	}
	plugins := make([]Plugin, 0, len(c.plugins))
	for _, plugin := range c.plugins {
		plugins = append(plugins, plugin)
	}
	c.mu.Unlock()

	var errs []error
	for _, user := range users {
		if err := user.closeWithContext(ctx); err != nil {
			errs = append(errs, err)
		}
	}

	for _, plugin := range plugins {
		done := make(chan error, 1)
		go func(p Plugin) {
			done <- p.Shutdown(ctx)
		}(plugin)

		select {
		case err := <-done:
			if err != nil {
				errs = append(errs, err)
			}
		case <-ctx.Done():
			errs = append(errs, ctx.Err())
		}
	}

	if c.impairmentDone != nil {
		c.impairmentStop.Do(func() { close(c.impairmentDone) })
	}
	if c.impairmentRouter != nil {
		if err := c.impairmentRouter.Stop(); err != nil {
			errs = append(errs, fmt.Errorf("impairment router stop: %w", err))
		}
	}

	return errors.Join(errs...)
}

func (c *Client) JoinAllRooms(ctx context.Context) error {
	return c.RunScenario(ctx, DefaultScenarioID)
}

// expandRoomName generates the room name for a given index in a multi-room
// setup. If the base name ends with digits, those digits are parsed as a
// number and incremented by offset. For index 0 the original name is returned.
//
//	expandRoomName("room-1234", 0) → "room-1234"
//	expandRoomName("room-1234", 1) → "room-1235"
//	expandRoomName("room-1234", 2) → "room-1236"
//	expandRoomName("nodigits", 1)  → "nodigits_1"
func expandRoomName(base string, offset int) string {
	if offset == 0 {
		return base
	}
	end := len(base)
	if end == 0 || base[end-1] < '0' || base[end-1] > '9' {
		return base + "_" + strconv.Itoa(offset)
	}
	start := end - 1
	for start > 0 && base[start-1] >= '0' && base[start-1] <= '9' {
		start--
	}
	n, err := strconv.ParseInt(base[start:end], 10, 64)
	if err != nil {
		return base + "_" + strconv.Itoa(offset)
	}
	return base[:start] + strconv.FormatInt(n+int64(offset), 10)
}

func (c *Client) getPlugin(pluginID string) Plugin {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.plugins[pluginID]
}
