package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/metrics"
)

const (
	Subprotocol = "metis.v1"

	DefaultHeartbeat                   = 30 * time.Second
	DefaultIdleTimeout                 = 90 * time.Second
	DefaultSubTimeout                  = 5 * time.Second
	DefaultWriteTimeout                = 10 * time.Second
	DefaultSubCooldown                 = 2 * time.Second
	DefaultOutboundBuf                 = 64
	DefaultSlowCutoff                  = 256
	DefaultMaxConnsPerUser             = 5
	DefaultReadLimit                   = 64 * 1024
	DefaultMaxPresencePerTopic         = 50
	DefaultMaxWorkspacePresenceClients = 100
	DefaultPresenceBroadcastInterval   = 500 * time.Millisecond
	ReplayBufferMaxFrames              = 4096
	ReplayBufferTTL                    = 5 * time.Minute
	PresenceTTL                        = 45 * time.Second

	aclClusterTopic = "acl:cluster"

	CloseSubTimeout websocket.StatusCode = 4408
)

// Frame types on the wire and over the Wails in-process event bus.
const (
	FrameHello      = "hello"
	FrameSub        = "sub"
	FrameSubscribed = "subscribed"
	FramePing       = "ping"
	FrameInv        = "inv"
	FramePresence   = "presence"
	FrameLease      = "lease"
	FrameResync     = "resync"
	FrameError      = "error"
	FrameACLChanged = "acl.changed"
	FramePageEdited = "page_edited"
)

// Frame represents a WebSocket or Wails local-sink JSON frame.
type Frame struct {
	Type        string           `json:"type"`
	Kind        string           `json:"kind,omitempty"`
	ConnID      string           `json:"conn_id,omitempty"`
	Epoch       string           `json:"epoch,omitempty"`
	Seq         int64            `json:"seq,omitempty"`
	HeartbeatMS int64            `json:"heartbeat_ms,omitempty"`
	User        *UserRef         `json:"user,omitempty"`
	Topics      []string         `json:"topics,omitempty"`
	Denied      []string         `json:"denied,omitempty"`
	Versions    map[string]int64 `json:"versions,omitempty"`
	Topic       string           `json:"topic,omitempty"`
	Version     int64            `json:"version,omitempty"`
	Rev         int64            `json:"rev,omitempty"`
	Parts       []string         `json:"parts,omitempty"`
	Changed     []string         `json:"changed,omitempty"`
	UpdatedBy   string           `json:"updated_by,omitempty"`
	OriginConn  string           `json:"origin_conn,omitempty"`
	Users       []PresenceEntry  `json:"users,omitempty"`
	TotalUsers  int              `json:"total_users,omitempty"`
	BlockID     string           `json:"block_id,omitempty"`
	Field       string           `json:"field,omitempty"`
	Holder      *UserRef         `json:"holder,omitempty"`
	ExpiresAt   string           `json:"expires_at,omitempty"`
	State       string           `json:"state,omitempty"`
	Reason      string           `json:"reason,omitempty"`
	SnapshotURL string           `json:"snapshot_url,omitempty"`
	Code        string           `json:"code,omitempty"`
	Message     string           `json:"message,omitempty"`
	Retryable   bool             `json:"retryable,omitempty"`
	PageID      string           `json:"page_id,omitempty"`
	WorkspaceID string           `json:"workspace_id,omitempty"`
	ACLEpoch    int64            `json:"acl_epoch,omitempty"`
	Revoked     bool             `json:"revoked,omitempty"`
}

type UserRef struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Color string `json:"color,omitempty"`
}

type PresenceEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Color   string `json:"color,omitempty"`
	BlockID string `json:"block_id,omitempty"`
	TS      string `json:"ts"`
}

type subPayload struct {
	Type     string   `json:"type"`
	ClientID string   `json:"client_id,omitempty"`
	Topics   []string `json:"topics,omitempty"`
	Since    int64    `json:"since,omitempty"`
	Epoch    string   `json:"epoch,omitempty"`
	Topic    string   `json:"topic,omitempty"`
	BlockID  string   `json:"block_id,omitempty"`
}

type HubOptions struct {
	Broker                      Broker
	NodeID                      string
	Tickets                     *TicketManager
	AllowedOrigins              []string
	AuthorizeTopic              func(ctx context.Context, userID, workspaceID, topic string) bool
	ValidateSession             func(ctx context.Context, sessionID, userID string) bool
	OnACLChanged                func(workspaceID, pageID string, aclEpoch int64)
	OnDisconnect                func(userID, clientID string)
	TopicVersion                func(ctx context.Context, topic string) int64
	LookupUser                  func(ctx context.Context, userID string) UserRef
	SnapshotURL                 func(topic string) string
	HeartbeatInterval           time.Duration
	IdleTimeout                 time.Duration
	SubTimeout                  time.Duration
	WriteTimeout                time.Duration
	SubCooldown                 time.Duration
	OutboundBufSize             int
	SlowCutoff                  int
	MaxConnsPerUser             int
	MaxPresencePerTopic         int
	MaxWorkspacePresenceClients int
	PresenceBroadcastInterval   time.Duration
	ReadLimit                   int64
	Now                         func() time.Time
	Metrics                     *metrics.Registry
}

type bufferedFrame struct {
	seq   int64
	ts    time.Time
	frame Frame
}

type wsWorkspaceState struct {
	seq    int64
	buffer []bufferedFrame
}

type localSink struct {
	id          string
	workspaceID string
	userID      string
	emit        func(event string, payload any)
}

type presenceKey struct {
	workspaceID string
	topic       string
	userID      string
}

type presenceRecord struct {
	entry     PresenceEntry
	expiresAt time.Time
}

type topicKey struct {
	wsID  string
	topic string
}

type presenceBroadcastState struct {
	lastSent time.Time
	dirty    bool
	timer    *time.Timer
	gen      uint64
}

type clientConn struct {
	id          string
	hub         *Hub
	ws          *websocket.Conn
	userID      string
	userRef     UserRef
	workspaceID string
	sessionID   string

	mu           sync.Mutex
	clientID     string
	topics       map[string]bool
	hasSubbed    bool
	lastSubAt    time.Time
	lastSubSince int64
	lastSubEpoch string
	queue        []Frame
	closed       bool
	wakeCh       chan struct{}
	keepaliveCh  chan struct{}
	closeCode    websocket.StatusCode
	closeMsg     string
}

type brokerTopicSub struct {
	mu    sync.Mutex
	count int
	unsub func()
}

// Hub manages WebSocket connections, workspace replay buffers, coalescing,
// presence, and zero-port Wails v3 in-process event sinks.
type Hub struct {
	epoch                string
	nodeID               string
	broker               Broker
	hasTickets           bool
	hasOrigins           bool
	hasAuthTopic         bool
	hasValSess           bool
	hasOnACLChanged      bool
	hasOnDisconnect      bool
	hasTopicVer          bool
	hasLookup            bool
	hasNow               bool
	hasMetrics           bool
	tickets              *TicketManager
	allowedOrigins       map[string]bool
	authorizeTopic       func(ctx context.Context, userID, workspaceID, topic string) bool
	validateSession      func(ctx context.Context, sessionID, userID string) bool
	onACLChanged         func(workspaceID, pageID string, aclEpoch int64)
	onDisconnect         func(userID, clientID string)
	aclUnsub             func()
	topicVersion         func(ctx context.Context, topic string) int64
	lookupUser           func(ctx context.Context, userID string) UserRef
	snapshotURL          func(topic string) string
	heartbeat            time.Duration
	idleTimeout          time.Duration
	subTimeout           time.Duration
	writeTimeout         time.Duration
	subCooldown          time.Duration
	outboundBuf          int
	slowCutoff           int
	maxConnsUser         int
	maxPresencePerTopic  int
	maxWSPresenceClients int
	presenceInterval     time.Duration
	readLimit            int64
	nowFn                func() time.Time
	metrics              *metrics.Registry

	mu                 sync.Mutex
	workspaces         map[string]*wsWorkspaceState
	conns              map[string]*clientConn
	userConns          map[string]map[string]*clientConn
	wsConnCounts       map[string]int
	sinks              map[string]localSink
	brokerSubs         map[string]*brokerTopicSub
	presence           map[presenceKey]presenceRecord
	presenceBroadcasts map[topicKey]*presenceBroadcastState
	activeCount        int64
	closed             bool
	stopCh             chan struct{}
	closeOnce          sync.Once
	wg                 sync.WaitGroup
}

// NewHubWithOptions constructs a realtime Hub using opts (alias for NewHub).
func NewHubWithOptions(opts HubOptions) *Hub {
	return NewHub(opts)
}

// NewHub constructs an in-process realtime Hub.
func NewHub(opts HubOptions) *Hub {
	nowFn := opts.Now
	hasNow := nowFn != nil
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	tickets := opts.Tickets
	hasTickets := tickets != nil
	if tickets == nil {
		tickets = NewTicketManager(nil, nowFn)
	}
	m := opts.Metrics
	hasMetrics := m != nil
	if m == nil {
		m = metrics.DefaultRegistry
	}
	broker := opts.Broker
	if broker == nil {
		broker = newInProcessBrokerWithNow(nowFn)
	}
	tickets.SetBroker(broker)
	nodeID := strings.TrimSpace(opts.NodeID)
	if nodeID == "" {
		nodeID = ids.New()
	}

	origins := make(map[string]bool, len(opts.AllowedOrigins))
	for _, o := range opts.AllowedOrigins {
		if norm := NormalizeOrigin(o); norm != "" {
			origins[norm] = true
		}
	}
	hasOrigins := len(origins) > 0

	hb := opts.HeartbeatInterval
	if hb <= 0 {
		hb = DefaultHeartbeat
	}
	idle := opts.IdleTimeout
	if idle <= 0 {
		idle = DefaultIdleTimeout
	}
	subTO := opts.SubTimeout
	if subTO <= 0 {
		subTO = DefaultSubTimeout
	}
	writeTO := opts.WriteTimeout
	if writeTO <= 0 {
		writeTO = DefaultWriteTimeout
	}
	subCool := opts.SubCooldown
	if subCool <= 0 {
		subCool = DefaultSubCooldown
	}
	outBuf := opts.OutboundBufSize
	if outBuf <= 0 {
		outBuf = DefaultOutboundBuf
	}
	slowCut := opts.SlowCutoff
	if slowCut <= 0 {
		slowCut = DefaultSlowCutoff
	}
	maxConns := opts.MaxConnsPerUser
	if maxConns <= 0 {
		maxConns = DefaultMaxConnsPerUser
	}
	maxPres := opts.MaxPresencePerTopic
	if maxPres <= 0 {
		maxPres = DefaultMaxPresencePerTopic
	}
	maxWSPres := opts.MaxWorkspacePresenceClients
	if maxWSPres <= 0 {
		maxWSPres = DefaultMaxWorkspacePresenceClients
	}
	presInterval := opts.PresenceBroadcastInterval
	if presInterval <= 0 {
		presInterval = DefaultPresenceBroadcastInterval
	}
	readLim := opts.ReadLimit
	if readLim <= 0 {
		readLim = DefaultReadLimit
	}

	authFn := opts.AuthorizeTopic
	hasAuthTopic := authFn != nil
	if authFn == nil {
		authFn = func(context.Context, string, string, string) bool { return false }
	}
	snapFn := opts.SnapshotURL
	if snapFn == nil {
		snapFn = defaultSnapshotURL
	}

	h := &Hub{
		epoch:                ids.New(),
		nodeID:               nodeID,
		broker:               broker,
		hasTickets:           hasTickets,
		hasOrigins:           hasOrigins,
		hasAuthTopic:         hasAuthTopic,
		hasValSess:           opts.ValidateSession != nil,
		hasOnACLChanged:      opts.OnACLChanged != nil,
		hasOnDisconnect:      opts.OnDisconnect != nil,
		hasTopicVer:          opts.TopicVersion != nil,
		hasLookup:            opts.LookupUser != nil,
		hasNow:               hasNow,
		hasMetrics:           hasMetrics,
		tickets:              tickets,
		allowedOrigins:       origins,
		authorizeTopic:       authFn,
		validateSession:      opts.ValidateSession,
		onACLChanged:         opts.OnACLChanged,
		onDisconnect:         opts.OnDisconnect,
		topicVersion:         opts.TopicVersion,
		lookupUser:           opts.LookupUser,
		snapshotURL:          snapFn,
		heartbeat:            hb,
		idleTimeout:          idle,
		subTimeout:           subTO,
		writeTimeout:         writeTO,
		subCooldown:          subCool,
		outboundBuf:          outBuf,
		slowCutoff:           slowCut,
		maxConnsUser:         maxConns,
		maxPresencePerTopic:  maxPres,
		maxWSPresenceClients: maxWSPres,
		presenceInterval:     presInterval,
		readLimit:            readLim,
		nowFn:                nowFn,
		metrics:              m,
		workspaces:           make(map[string]*wsWorkspaceState),
		conns:                make(map[string]*clientConn),
		userConns:            make(map[string]map[string]*clientConn),
		wsConnCounts:         make(map[string]int),
		sinks:                make(map[string]localSink),
		brokerSubs:           make(map[string]*brokerTopicSub),
		presence:             make(map[presenceKey]presenceRecord),
		presenceBroadcasts:   make(map[topicKey]*presenceBroadcastState),
		stopCh:               make(chan struct{}),
	}
	h.wg.Add(1)
	go h.presenceSweeperLoop()
	if broker != nil {
		if unsub, err := broker.Subscribe(context.Background(), aclClusterTopic, h.handleClusterACLFrame); err == nil && unsub != nil {
			h.mu.Lock()
			if h.closed {
				h.mu.Unlock()
				unsub()
			} else {
				h.aclUnsub = unsub
				h.mu.Unlock()
			}
		}
	}
	return h
}

// SetOnACLChanged registers a callback invoked on local or cluster-broadcast ACL change events.
func (h *Hub) SetOnACLChanged(fn func(workspaceID, pageID string, aclEpoch int64)) {
	if h == nil || fn == nil {
		return
	}
	h.mu.Lock()
	h.onACLChanged = fn
	h.hasOnACLChanged = true
	h.mu.Unlock()
}

// SetOnACLChangedIfUnset registers fn only if no OnACLChanged callback has been configured yet.
func (h *Hub) SetOnACLChangedIfUnset(fn func(workspaceID, pageID string, aclEpoch int64)) {
	if h == nil || fn == nil {
		return
	}
	h.mu.Lock()
	if !h.hasOnACLChanged {
		h.onACLChanged = fn
		h.hasOnACLChanged = true
	}
	h.mu.Unlock()
}

// SetOnDisconnect registers a callback invoked when the last WebSocket for (userID, clientID) disconnects.
func (h *Hub) SetOnDisconnect(fn func(userID, clientID string)) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.onDisconnect = fn
	h.hasOnDisconnect = fn != nil
	h.mu.Unlock()
}

// AttachServerDefaults populates server authentication/authorization callbacks and
// ticket signing settings on a pre-built Hub when they were not explicitly configured.
// Intended to be invoked once during server initialization before serving requests.
func (h *Hub) AttachServerDefaults(opts HubOptions) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.hasNow && opts.Now != nil {
		h.nowFn = opts.Now
		h.hasNow = true
		if ipb, ok := h.broker.(*InProcessBroker); ok && ipb != nil {
			ipb.setNowFn(opts.Now)
		}
	}
	if !h.hasTickets && opts.Tickets != nil {
		opts.Tickets.SetBroker(h.broker)
		h.tickets = opts.Tickets
		h.hasTickets = true
	}
	if !h.hasOrigins && len(opts.AllowedOrigins) > 0 {
		origins := make(map[string]bool, len(opts.AllowedOrigins))
		for _, o := range opts.AllowedOrigins {
			if norm := NormalizeOrigin(o); norm != "" {
				origins[norm] = true
			}
		}
		h.allowedOrigins = origins
		h.hasOrigins = len(origins) > 0
	}
	if !h.hasAuthTopic && opts.AuthorizeTopic != nil {
		h.authorizeTopic = opts.AuthorizeTopic
		h.hasAuthTopic = true
	}
	if !h.hasValSess && opts.ValidateSession != nil {
		h.validateSession = opts.ValidateSession
		h.hasValSess = true
	}
	if !h.hasOnACLChanged && opts.OnACLChanged != nil {
		h.onACLChanged = opts.OnACLChanged
		h.hasOnACLChanged = true
	}
	if !h.hasOnDisconnect && opts.OnDisconnect != nil {
		h.onDisconnect = opts.OnDisconnect
		h.hasOnDisconnect = true
	}
	if !h.hasTopicVer && opts.TopicVersion != nil {
		h.topicVersion = opts.TopicVersion
		h.hasTopicVer = true
	}
	if !h.hasLookup && opts.LookupUser != nil {
		h.lookupUser = opts.LookupUser
		h.hasLookup = true
	}
	if !h.hasMetrics && opts.Metrics != nil {
		h.metrics = opts.Metrics
		h.hasMetrics = true
	}
}

// Broker returns the Broker configured on this Hub.
func (h *Hub) Broker() Broker {
	if h == nil {
		return nil
	}
	return h.broker
}

// AllowWatchNotify gates watched-page edit notifications per (pageID, userID) via the Hub's Broker.
func (h *Hub) AllowWatchNotify(ctx context.Context, pageID, userID string, cooldown time.Duration) (bool, error) {
	if h == nil || h.broker == nil {
		return true, nil
	}
	return h.broker.AllowWatchNotify(ctx, pageID, userID, cooldown)
}

func (h *Hub) presenceSweeperLoop() {
	defer h.wg.Done()
	interval := PresenceTTL / 5
	if interval <= 0 {
		interval = 2 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-h.stopCh:
			return
		case <-t.C:
			h.SweepExpiredPresence()
		}
	}
}

func defaultSnapshotURL(topic string) string {
	if strings.HasPrefix(topic, "page:") {
		return "/api/v1/pages/" + strings.TrimPrefix(topic, "page:") + "/snapshot"
	}
	return ""
}

// Epoch returns the random per-process hub epoch.
func (h *Hub) Epoch() string { return h.epoch }

// Tickets returns the hub's TicketManager.
func (h *Hub) Tickets() *TicketManager { return h.tickets }

// CurrentSeq returns the current workspace monotonic sequence number.
func (h *Hub) CurrentSeq(wsID string) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st, ok := h.workspaces[wsID]; ok {
		return st.seq
	}
	return 0
}

// ActiveConnections returns the count of active WebSocket connections.
func (h *Hub) ActiveConnections() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.conns)
}

// WorkspaceConnections returns the count of active WebSocket connections in workspaceID.
func (h *Hub) WorkspaceConnections(workspaceID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wsConnCounts[workspaceID]
}

// AllowWorkspacePresence reports whether workspace-wide presence:<ws> subscriptions
// and broadcasts are permitted given MaxWorkspacePresenceClients.
func (h *Hub) AllowWorkspacePresence(workspaceID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.allowWorkspacePresenceLocked(workspaceID)
}

func (h *Hub) allowWorkspacePresenceLocked(workspaceID string) bool {
	if h.maxWSPresenceClients <= 0 {
		return true
	}
	return h.wsConnCounts[workspaceID] <= h.maxWSPresenceClients
}

// Close closes all active WebSocket connections and clears local sinks for graceful shutdown.
func (h *Hub) Close() error {
	h.closeOnce.Do(func() {
		if h.stopCh != nil {
			close(h.stopCh)
		}
	})
	h.mu.Lock()
	h.closed = true
	for _, st := range h.presenceBroadcasts {
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		st.dirty = false
	}
	h.presenceBroadcasts = make(map[topicKey]*presenceBroadcastState)
	conns := make([]*clientConn, 0, len(h.conns))
	for _, c := range h.conns {
		conns = append(conns, c)
	}
	h.sinks = make(map[string]localSink)
	subs := make(map[string]*brokerTopicSub, len(h.brokerSubs))
	for t, st := range h.brokerSubs {
		st.count = 0
		subs[t] = st
	}
	aclUnsub := h.aclUnsub
	h.aclUnsub = nil
	h.mu.Unlock()

	if aclUnsub != nil {
		aclUnsub()
	}
	for t, st := range subs {
		h.reconcileBrokerSub(t, st)
	}
	for _, c := range conns {
		c.closeWith(websocket.StatusGoingAway, "server shutting down")
	}
	h.wg.Wait()
	return nil
}

// RegisterLocalSink registers a zero-port in-process event sink (e.g., Wails v3 app.Event.Emit)
// receiving identical JSON frames for workspaceID/userID without opening any TCP socket.
func (h *Hub) RegisterLocalSink(wsID, userID string, emit func(event string, payload any)) (unsubscribe func()) {
	if emit == nil {
		return func() {}
	}
	id := ids.New()
	h.mu.Lock()
	h.sinks[id] = localSink{
		id:          id,
		workspaceID: wsID,
		userID:      userID,
		emit:        emit,
	}
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.sinks, id)
		h.mu.Unlock()
	}
}

// HandleWS upgrades an authenticated WebSocket connection using a single-use ticket,
// validates Origin and Sec-WebSocket-Protocol (metis.v1), enforces per-user connection limits,
// and runs the read/write/heartbeat loops. Cookie-only upgrades without a valid ticket are rejected.
func (h *Hub) HandleWS(w http.ResponseWriter, r *http.Request) {
	ticket := r.URL.Query().Get("ticket")
	if ticket == "" {
		http.Error(w, "missing websocket ticket", http.StatusUnauthorized)
		return
	}

	origin := r.Header.Get("Origin")
	if !h.isOriginAllowed(r, origin) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}

	if !offersSubprotocol(r.Header.Get("Sec-WebSocket-Protocol"), Subprotocol) {
		http.Error(w, "missing required subprotocol metis.v1", http.StatusBadRequest)
		return
	}

	claims, err := h.tickets.ConsumeTicketContext(r.Context(), ticket, origin)
	if err != nil {
		if errors.Is(err, ErrTicketOriginMismatch) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if !h.reserveUserSlot(claims.UserID) {
		http.Error(w, "too many concurrent websocket connections", http.StatusTooManyRequests)
		return
	}

	acceptOpts := websocket.AcceptOptions{
		Subprotocols:       []string{Subprotocol},
		CompressionMode:    websocket.CompressionContextTakeover,
		InsecureSkipVerify: true, // Origin already strictly validated above.
	}

	wsConn, err := websocket.Accept(w, r, &acceptOpts)
	if err != nil {
		h.releasePendingSlot(claims.UserID)
		return
	}
	if wsConn.Subprotocol() != Subprotocol {
		h.releasePendingSlot(claims.UserID)
		_ = wsConn.Close(websocket.StatusPolicyViolation, "missing metis.v1 subprotocol")
		return
	}
	wsConn.SetReadLimit(h.readLimit)

	conn := &clientConn{
		id:          ids.New(),
		hub:         h,
		ws:          wsConn,
		userID:      claims.UserID,
		workspaceID: claims.WorkspaceID,
		sessionID:   claims.SessionID,
		topics:      make(map[string]bool),
		wakeCh:      make(chan struct{}, 1),
		keepaliveCh: make(chan struct{}, 1),
	}

	if !h.registerConn(conn) {
		_ = wsConn.Close(websocket.StatusTryAgainLater, "too many concurrent websocket connections")
		return
	}

	var uref UserRef
	if h.lookupUser != nil {
		uref = h.lookupUser(r.Context(), claims.UserID)
	}
	if uref.ID == "" {
		uref.ID = claims.UserID
	}
	conn.userRef = uref

	// Send initial hello frame.
	conn.enqueue(Frame{
		Type:        FrameHello,
		ConnID:      conn.id,
		Epoch:       h.epoch,
		Seq:         h.CurrentSeq(claims.WorkspaceID),
		HeartbeatMS: h.heartbeat.Milliseconds(),
		User:        &uref,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		conn.writeLoop(ctx, cancel)
	}()

	conn.readLoop(ctx, cancel)
	cancel()
	conn.closeQueue(websocket.StatusNormalClosure, "")
	wg.Wait()
	h.unregisterConn(conn)
}

func (h *Hub) isOriginAllowed(r *http.Request, origin string) bool {
	if origin == "" {
		return len(h.allowedOrigins) == 0
	}
	norm := NormalizeOrigin(origin)
	if len(h.allowedOrigins) > 0 {
		return h.allowedOrigins[norm]
	}
	// Default: allow same host when AllowedOrigins is unset.
	if r.Host != "" {
		hostLower := strings.ToLower(r.Host)
		if norm == "https://"+hostLower || norm == "http://"+hostLower {
			return true
		}
	}
	return false
}

func offersSubprotocol(headerVal, want string) bool {
	for _, p := range strings.Split(headerVal, ",") {
		if strings.TrimSpace(p) == want {
			return true
		}
	}
	return false
}

func (h *Hub) reserveUserSlot(userID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.userConns[userID]) < h.maxConnsUser
}

func (h *Hub) releasePendingSlot(string) {}

func (h *Hub) registerConn(c *clientConn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.userConns[c.userID]) >= h.maxConnsUser {
		return false
	}
	h.conns[c.id] = c
	if h.userConns[c.userID] == nil {
		h.userConns[c.userID] = make(map[string]*clientConn)
	}
	h.userConns[c.userID][c.id] = c
	h.wsConnCounts[c.workspaceID]++
	h.activeCount = int64(len(h.conns))
	h.metrics.SetGaugeWithLabels("metis_ws_connections", metrics.Labels{"state": "open"}, h.activeCount)
	return true
}

func (h *Hub) unregisterConn(c *clientConn) {
	c.mu.Lock()
	prevTopics := make([]string, 0, len(c.topics))
	for t := range c.topics {
		prevTopics = append(prevTopics, t)
	}
	c.topics = nil
	clientID := c.clientID
	c.mu.Unlock()

	var onDisconnect func(userID, clientID string)
	otherClientConn := false

	h.mu.Lock()
	delete(h.conns, c.id)
	if m := h.userConns[c.userID]; m != nil {
		delete(m, c.id)
		if clientID != "" {
			for _, other := range m {
				other.mu.Lock()
				otherCID := other.clientID
				other.mu.Unlock()
				if otherCID == clientID {
					otherClientConn = true
					break
				}
			}
		}
		if len(m) == 0 {
			delete(h.userConns, c.userID)
		}
	}
	if n := h.wsConnCounts[c.workspaceID]; n <= 1 {
		delete(h.wsConnCounts, c.workspaceID)
	} else {
		h.wsConnCounts[c.workspaceID] = n - 1
	}
	h.activeCount = int64(len(h.conns))
	h.metrics.SetGaugeWithLabels("metis_ws_connections", metrics.Labels{"state": "open"}, h.activeCount)
	if clientID != "" && !otherClientConn && !h.closed {
		onDisconnect = h.onDisconnect
	}
	h.mu.Unlock()

	for _, t := range prevTopics {
		if strings.HasPrefix(t, "page:") || strings.HasPrefix(t, "presence:") {
			h.removeUserPresenceIfUnconnected(c.workspaceID, t, c.userID)
		}
	}
	h.releaseTopics(prevTopics)
	_ = c.ws.CloseNow()
	if onDisconnect != nil {
		onDisconnect(c.userID, clientID)
	}
}

func (c *clientConn) readLoop(ctx context.Context, cancel context.CancelFunc) {
	subTimer := time.NewTimer(c.hub.subTimeout)
	defer subTimer.Stop()

	idleTimer := time.NewTimer(c.hub.idleTimeout)
	defer idleTimer.Stop()

	type readRes struct {
		msg []byte
		err error
	}
	readCh := make(chan readRes, 1)
	go func() {
		for {
			_, data, err := c.ws.Read(ctx)
			select {
			case readCh <- readRes{msg: data, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-subTimer.C:
			c.mu.Lock()
			subbed := c.hasSubbed
			c.mu.Unlock()
			if !subbed {
				c.closeWith(CloseSubTimeout, "sub timeout")
				cancel()
				return
			}
		case <-idleTimer.C:
			c.closeWith(websocket.StatusNormalClosure, "idle timeout")
			cancel()
			return
		case <-c.keepaliveCh:
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(c.hub.idleTimeout)
		case res := <-readCh:
			if res.err != nil {
				return
			}
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(c.hub.idleTimeout)
			c.handleInbound(ctx, res.msg)
		}
	}
}

func (c *clientConn) handleInbound(ctx context.Context, raw []byte) {
	var msg subPayload
	if err := json.Unmarshal(raw, &msg); err != nil {
		c.enqueue(Frame{
			Type:      FrameError,
			Code:      "bad_frame",
			Message:   "invalid JSON frame",
			Retryable: false,
		})
		return
	}
	if msg.Type == FramePing {
		return
	}
	if msg.Type == FramePresence {
		topic := strings.TrimSpace(msg.Topic)
		if topic == "" || (!strings.HasPrefix(topic, "page:") && !strings.HasPrefix(topic, "presence:")) {
			return
		}
		c.mu.Lock()
		subscribed := c.topics[topic]
		c.mu.Unlock()
		if subscribed || c.hub.authorizeTopic(ctx, c.userID, c.workspaceID, topic) {
			c.hub.UpdatePresence(c.workspaceID, topic, c.userRef, strings.TrimSpace(msg.BlockID))
		}
		return
	}
	if msg.Type != "" && msg.Type != FrameSub {
		c.enqueue(Frame{
			Type:      FrameError,
			Code:      "unknown_frame",
			Message:   "unsupported client frame type",
			Retryable: false,
		})
		return
	}

	now := c.hub.nowFn()
	// Ignore duplicate identical sub frames (e.g. concurrent open + hello) without hitting subCooldown.
	reqSet := make(map[string]bool, len(msg.Topics))
	for _, t := range msg.Topics {
		if tt := strings.TrimSpace(t); tt != "" {
			reqSet[tt] = true
		}
	}
	c.mu.Lock()
	if cid := strings.TrimSpace(msg.ClientID); cid != "" {
		c.clientID = cid
	}
	sameTopics := c.hasSubbed && len(reqSet) == len(c.topics)
	if sameTopics {
		for t := range reqSet {
			if !c.topics[t] {
				sameTopics = false
				break
			}
		}
	}
	sameEpoch := msg.Epoch == "" || msg.Epoch == c.hub.epoch
	if sameTopics && msg.Since == 0 && sameEpoch {
		c.mu.Unlock()
		return
	}
	sameSub := sameTopics && msg.Since == c.lastSubSince && msg.Epoch == c.lastSubEpoch
	if !sameSub && c.hasSubbed && now.Sub(c.lastSubAt) < c.hub.subCooldown {
		c.mu.Unlock()
		c.enqueue(Frame{
			Type:      FrameError,
			Code:      "rate_limited",
			Message:   "sub rate limit exceeded",
			Retryable: true,
		})
		return
	}
	c.hasSubbed = true
	c.lastSubAt = now
	c.lastSubSince = msg.Since
	c.lastSubEpoch = msg.Epoch
	c.mu.Unlock()

	allowed := make([]string, 0, len(msg.Topics))
	denied := make([]string, 0)
	versions := make(map[string]int64)
	topicSet := make(map[string]bool, len(msg.Topics))

	for _, topic := range msg.Topics {
		topic = strings.TrimSpace(topic)
		if topic == "" || topicSet[topic] {
			continue
		}
		if c.hub.authorizeTopic(ctx, c.userID, c.workspaceID, topic) {
			topicSet[topic] = true
			allowed = append(allowed, topic)
			if c.hub.topicVersion != nil {
				versions[topic] = c.hub.topicVersion(ctx, topic)
			}
		} else {
			denied = append(denied, topic)
		}
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	prevTopics := c.topics
	c.topics = topicSet
	c.mu.Unlock()

	c.hub.applyTopicDelta(prevTopics, topicSet)

	curSeq, replay, needResync, resyncReason := c.hub.collectReplay(c.workspaceID, topicSet, msg.Since, msg.Epoch)
	c.enqueue(Frame{
		Type:     FrameSubscribed,
		Topics:   allowed,
		Denied:   denied,
		Versions: versions,
		Seq:      curSeq,
	})

	for t := range prevTopics {
		if !topicSet[t] && (strings.HasPrefix(t, "page:") || strings.HasPrefix(t, "presence:")) {
			c.hub.removeUserPresenceIfUnconnected(c.workspaceID, t, c.userID)
		}
	}

	if needResync {
		snapTopic := ""
		if len(allowed) > 0 {
			snapTopic = allowed[0]
		}
		c.enqueue(Frame{
			Type:        FrameResync,
			Reason:      resyncReason,
			SnapshotURL: c.hub.snapshotURL(snapTopic),
		})
		return
	}

	for _, f := range replay {
		c.enqueue(f)
	}
}

func (c *clientConn) writeLoop(ctx context.Context, cancel context.CancelFunc) {
	pingTicker := time.NewTicker(c.hub.heartbeat)
	defer pingTicker.Stop()

	missedDeadlines := 0
	for {
		c.mu.Lock()
		if c.closed {
			code := c.closeCode
			reason := c.closeMsg
			c.mu.Unlock()
			if code != 0 {
				_ = c.ws.Close(code, reason)
			}
			return
		}
		if len(c.queue) > 0 {
			frame := c.queue[0]
			c.queue = c.queue[1:]
			c.mu.Unlock()

			raw, err := json.Marshal(frame)
			if err != nil {
				continue
			}
			wctx, wcancel := context.WithTimeout(ctx, c.hub.writeTimeout)
			err = c.ws.Write(wctx, websocket.MessageText, raw)
			wcancel()
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					missedDeadlines++
					if missedDeadlines >= 2 {
						_ = c.ws.Close(websocket.StatusTryAgainLater, "write timeout")
						cancel()
						return
					}
					continue
				}
				cancel()
				return
			}
			missedDeadlines = 0
			continue
		}
		c.mu.Unlock()

		select {
		case <-ctx.Done():
			return
		case <-c.wakeCh:
		case <-pingTicker.C:
			pctx, pcancel := context.WithTimeout(ctx, c.hub.writeTimeout)
			err := c.ws.Ping(pctx)
			pcancel()
			if err != nil {
				missedDeadlines++
				if missedDeadlines >= 2 {
					_ = c.ws.Close(websocket.StatusTryAgainLater, "ping timeout")
					cancel()
					return
				}
			} else {
				missedDeadlines = 0
				c.resetIdle()
			}
		}
	}
}

func (c *clientConn) resetIdle() {
	select {
	case c.keepaliveCh <- struct{}{}:
	default:
	}
}

func (c *clientConn) enqueue(frame Frame) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}

	// Coalesce invalidations with matching (topic, parts): keep highest version.
	if frame.Type == FrameInv {
		for i := len(c.queue) - 1; i >= 0; i-- {
			q := c.queue[i]
			if q.Type == FrameInv && q.Topic == frame.Topic && slices.Equal(q.Parts, frame.Parts) {
				if frame.Version >= q.Version {
					c.queue[i] = frame
				}
				c.mu.Unlock()
				c.signalWriter()
				return
			}
		}
	}

	// Coalesce pending presence snapshots for the same topic.
	if frame.Type == FramePresence {
		for i := len(c.queue) - 1; i >= 0; i-- {
			q := c.queue[i]
			if q.Type == FramePresence && q.Topic == frame.Topic {
				c.queue[i] = frame
				c.mu.Unlock()
				c.signalWriter()
				return
			}
		}
	}

	// Backpressure handling: drop presence/lease frames first above outboundBuf (64).
	if len(c.queue) >= c.hub.outboundBuf {
		if frame.Type == FramePresence || frame.Type == FrameLease {
			c.hub.metrics.IncCounterWithLabels("metis_ws_frames_dropped_total", metrics.Labels{"reason": "backpressure"})
			c.mu.Unlock()
			return
		}
		// Evict oldest presence or lease frame in the queue before appending inv/control frames.
		evicted := false
		for i, q := range c.queue {
			if q.Type == FramePresence || q.Type == FrameLease {
				c.queue = append(c.queue[:i], c.queue[i+1:]...)
				c.hub.metrics.IncCounterWithLabels("metis_ws_frames_dropped_total", metrics.Labels{"reason": "backpressure"})
				evicted = true
				break
			}
		}
		if !evicted && len(c.queue) >= c.hub.slowCutoff {
			c.hub.metrics.IncCounterWithLabels("metis_ws_frames_dropped_total", metrics.Labels{"reason": "slow_consumer"})
			c.closed = true
			c.closeCode = websocket.StatusTryAgainLater
			c.closeMsg = "slow consumer"
			c.queue = nil
			c.mu.Unlock()
			c.signalWriter()
			_ = c.ws.Close(websocket.StatusTryAgainLater, "slow consumer")
			return
		}
	}

	c.queue = append(c.queue, frame)
	c.mu.Unlock()
	c.signalWriter()
}

func (c *clientConn) signalWriter() {
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

func (c *clientConn) closeWith(code websocket.StatusCode, reason string) {
	c.mu.Lock()
	alreadyClosed := c.closed
	if !c.closed {
		c.closed = true
	}
	c.mu.Unlock()
	c.signalWriter()
	if alreadyClosed {
		return
	}
	done := make(chan struct{})
	go func() {
		_ = c.ws.Close(code, reason)
		close(done)
	}()
	wait := c.hub.writeTimeout
	if wait <= 0 || wait > time.Second {
		wait = time.Second
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (c *clientConn) closeQueue(code websocket.StatusCode, reason string) {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.closeCode = code
		c.closeMsg = reason
	}
	c.mu.Unlock()
	c.signalWriter()
}

func (h *Hub) collectReplay(wsID string, topicSet map[string]bool, since int64, sinceEpoch string) (int64, []Frame, bool, string) {
	now := h.nowFn()
	h.mu.Lock()
	defer h.mu.Unlock()

	st := h.workspaces[wsID]
	if st == nil {
		if since > 0 {
			return 0, nil, true, "cursor_too_old"
		}
		if sinceEpoch != "" && sinceEpoch != h.epoch {
			return 0, nil, true, "epoch_changed"
		}
		return 0, nil, false, ""
	}

	h.pruneBufferLocked(st, now)
	if since <= 0 {
		if sinceEpoch != "" && sinceEpoch != h.epoch {
			return st.seq, nil, true, "epoch_changed"
		}
		return st.seq, nil, false, ""
	}
	if sinceEpoch != "" && sinceEpoch != h.epoch {
		return st.seq, nil, true, "epoch_changed"
	}
	if since > st.seq {
		return st.seq, nil, true, "cursor_too_old"
	}
	if since == st.seq {
		return st.seq, nil, false, ""
	}
	if len(st.buffer) == 0 || since < st.buffer[0].seq-1 {
		return st.seq, nil, true, "cursor_too_old"
	}

	var out []Frame
	for _, bf := range st.buffer {
		if bf.seq > since && topicSet[bf.frame.Topic] {
			out = append(out, bf.frame)
		}
	}
	return st.seq, out, false, ""
}

func (h *Hub) pruneBufferLocked(st *wsWorkspaceState, now time.Time) {
	cutoff := now.Add(-ReplayBufferTTL)
	dropIdx := 0
	for dropIdx < len(st.buffer) && st.buffer[dropIdx].ts.Before(cutoff) {
		dropIdx++
	}
	if dropIdx > 0 {
		st.buffer = st.buffer[dropIdx:]
	}
	if len(st.buffer) > ReplayBufferMaxFrames {
		st.buffer = st.buffer[len(st.buffer)-ReplayBufferMaxFrames:]
	}
}

// PublishInv broadcasts an invalidation frame for (workspaceID, topic, version, parts)
// to subscribed WebSocket connections and local Wails event sinks, recording it in the replay buffer.
func (h *Hub) PublishInv(workspaceID, topic string, version int64, parts []string, originConn string) int64 {
	now := h.nowFn()
	var targets []*clientConn
	var sinks []localSink

	h.mu.Lock()
	st := h.workspaces[workspaceID]
	if st == nil {
		st = &wsWorkspaceState{}
		h.workspaces[workspaceID] = st
	}
	st.seq++
	seq := st.seq
	frame := Frame{
		Type:       FrameInv,
		Seq:        seq,
		Topic:      topic,
		Version:    version,
		Parts:      slices.Clone(parts),
		OriginConn: originConn,
	}
	st.buffer = append(st.buffer, bufferedFrame{seq: seq, ts: now, frame: frame})
	h.pruneBufferLocked(st, now)

	for _, c := range h.conns {
		if c.workspaceID == workspaceID {
			targets = append(targets, c)
		}
	}
	for _, s := range h.sinks {
		if s.workspaceID == "" || s.workspaceID == workspaceID {
			sinks = append(sinks, s)
		}
	}
	h.mu.Unlock()

	for _, c := range targets {
		c.mu.Lock()
		subbed := c.topics[topic]
		c.mu.Unlock()
		if subbed {
			c.enqueue(frame)
		}
	}
	for _, s := range sinks {
		wsID := workspaceID
		if wsID == "" {
			wsID = s.workspaceID
		}
		if h.authorizeTopic(context.Background(), s.userID, wsID, topic) {
			s.emit(FrameInv, frame)
		}
	}
	h.publishToBroker(workspaceID, topic, frame)
	return seq
}

// PublishPresence broadcasts an ephemeral presence frame locally and via the configured Broker.
func (h *Hub) PublishPresence(workspaceID, topic string, frame Frame) {
	if frame.Type == "" {
		frame.Type = FramePresence
	}
	if frame.Topic == "" {
		frame.Topic = topic
	}
	h.broadcastEphemeral(workspaceID, topic, frame)
}

// PublishFrame broadcasts an arbitrary frame locally and via the configured Broker,
// preserving frame.Kind.
func (h *Hub) PublishFrame(workspaceID, topic string, frame Frame) {
	if frame.Topic == "" {
		frame.Topic = topic
	}
	if frame.WorkspaceID == "" {
		frame.WorkspaceID = workspaceID
	}
	if frame.Type == "" && frame.Kind != "" {
		frame.Type = frame.Kind
	}
	h.deliverLocalFrame(workspaceID, topic, frame)
	h.publishToBroker(workspaceID, topic, frame)
}

// PublishLease broadcasts an ephemeral lease state frame ("granted", "released", "expired").
func (h *Hub) PublishLease(workspaceID, topic, blockID, field string, holder UserRef, expiresAt time.Time, state string) {
	h.PublishLeaseForConn(workspaceID, topic, blockID, field, holder, "", expiresAt, state)
}

// PublishLeaseForConn broadcasts an ephemeral lease state frame with an explicit OriginConn.
func (h *Hub) PublishLeaseForConn(workspaceID, topic, blockID, field string, holder UserRef, originConn string, expiresAt time.Time, state string) {
	frame := Frame{
		Type:       FrameLease,
		Topic:      topic,
		BlockID:    blockID,
		Field:      field,
		Holder:     &holder,
		OriginConn: originConn,
		ExpiresAt:  expiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
		State:      state,
	}
	h.broadcastEphemeral(workspaceID, topic, frame)
}

// UpdatePresence records a user's presence on a topic (10s TTL) and broadcasts active users.
// Consecutive updates on the same topic within PresenceBroadcastInterval are coalesced after an
// immediate leading-edge broadcast.
func (h *Hub) UpdatePresence(workspaceID, topic string, user UserRef, blockID string) {
	now := h.nowFn()
	wallNow := time.Now()
	pk := presenceKey{workspaceID: workspaceID, topic: topic, userID: user.ID}
	tk := topicKey{wsID: workspaceID, topic: topic}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	if strings.HasPrefix(topic, "presence:") && !h.allowWorkspacePresenceLocked(workspaceID) {
		h.mu.Unlock()
		return
	}
	h.presence[pk] = presenceRecord{
		entry: PresenceEntry{
			ID:      user.ID,
			Name:    user.Name,
			Color:   user.Color,
			BlockID: blockID,
			TS:      now.Format("2006-01-02T15:04:05.000Z"),
		},
		expiresAt: now.Add(PresenceTTL),
	}

	frame, shouldSend := h.schedulePresenceBroadcastLocked(tk, now, wallNow)
	h.mu.Unlock()

	if shouldSend {
		h.broadcastEphemeral(workspaceID, topic, frame)
	}
}

func (h *Hub) buildPresenceFrameLocked(workspaceID, topic string, now time.Time) Frame {
	var active []PresenceEntry
	for k, rec := range h.presence {
		if !now.Before(rec.expiresAt) {
			delete(h.presence, k)
			continue
		}
		if k.workspaceID == workspaceID && k.topic == topic {
			active = append(active, rec.entry)
		}
	}
	slices.SortFunc(active, func(a, b PresenceEntry) int {
		return strings.Compare(a.ID, b.ID)
	})
	total := len(active)
	users := active
	if h.maxPresencePerTopic > 0 && len(users) > h.maxPresencePerTopic {
		users = users[:h.maxPresencePerTopic]
	}
	if users == nil {
		users = []PresenceEntry{}
	}
	return Frame{
		Type:       FramePresence,
		Topic:      topic,
		Users:      users,
		TotalUsers: total,
	}
}

func (h *Hub) schedulePresenceBroadcastLocked(tk topicKey, now, wallNow time.Time) (Frame, bool) {
	st := h.presenceBroadcasts[tk]
	if st == nil {
		st = &presenceBroadcastState{}
		h.presenceBroadcasts[tk] = st
	}
	if st.timer != nil {
		st.dirty = true
		return Frame{}, false
	}
	if h.presenceInterval <= 0 || st.lastSent.IsZero() || wallNow.Sub(st.lastSent) >= h.presenceInterval {
		st.lastSent = wallNow
		st.dirty = false
		return h.buildPresenceFrameLocked(tk.wsID, tk.topic, now), true
	}
	delay := h.presenceInterval - wallNow.Sub(st.lastSent)
	st.dirty = true
	st.gen++
	gen := st.gen
	st.timer = time.AfterFunc(delay, func() {
		h.flushPresenceBroadcast(tk, gen)
	})
	return Frame{}, false
}

func (h *Hub) flushPresenceBroadcast(tk topicKey, gen uint64) {
	now := h.nowFn()
	wallNow := time.Now()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	st := h.presenceBroadcasts[tk]
	if st == nil || st.gen != gen {
		h.mu.Unlock()
		return
	}
	st.timer = nil
	if !st.dirty {
		h.mu.Unlock()
		return
	}
	st.dirty = false
	st.lastSent = wallNow
	if strings.HasPrefix(tk.topic, "presence:") && !h.allowWorkspacePresenceLocked(tk.wsID) {
		h.mu.Unlock()
		return
	}
	frame := h.buildPresenceFrameLocked(tk.wsID, tk.topic, now)
	h.mu.Unlock()

	h.broadcastEphemeral(tk.wsID, tk.topic, frame)
}

// ListPresence returns currently live presence entries for (workspaceID, topic).
func (h *Hub) ListPresence(workspaceID, topic string) []PresenceEntry {
	now := h.nowFn()
	h.mu.Lock()
	defer h.mu.Unlock()

	var active []PresenceEntry
	for k, rec := range h.presence {
		if !now.Before(rec.expiresAt) {
			delete(h.presence, k)
			continue
		}
		if k.workspaceID == workspaceID && k.topic == topic {
			active = append(active, rec.entry)
		}
	}
	slices.SortFunc(active, func(a, b PresenceEntry) int {
		return strings.Compare(a.ID, b.ID)
	})
	return active
}

// SweepExpiredPresence removes expired presence records and broadcasts updated presence frames
// for every affected (workspace, topic).
func (h *Hub) SweepExpiredPresence() int {
	now := h.nowFn()
	wallNow := time.Now()
	affected := make(map[topicKey]bool)
	removed := 0

	h.mu.Lock()
	for k, rec := range h.presence {
		if !now.Before(rec.expiresAt) {
			delete(h.presence, k)
			affected[topicKey{wsID: k.workspaceID, topic: k.topic}] = true
			removed++
		}
	}
	for tk, st := range h.presenceBroadcasts {
		if st.timer == nil && !st.dirty && wallNow.Sub(st.lastSent) >= h.presenceInterval {
			delete(h.presenceBroadcasts, tk)
		}
	}
	if len(affected) == 0 || h.closed {
		h.mu.Unlock()
		return removed
	}

	type pendingSend struct {
		tk    topicKey
		frame Frame
	}
	sends := make([]pendingSend, 0, len(affected))
	for tk := range affected {
		if frame, ok := h.schedulePresenceBroadcastLocked(tk, now, wallNow); ok {
			sends = append(sends, pendingSend{tk: tk, frame: frame})
		}
	}
	h.mu.Unlock()

	for _, s := range sends {
		h.broadcastEphemeral(s.tk.wsID, s.tk.topic, s.frame)
	}
	return removed
}

func (h *Hub) removeUserPresenceIfUnconnected(workspaceID, topic, userID string) {
	now := h.nowFn()
	wallNow := time.Now()
	pk := presenceKey{workspaceID: workspaceID, topic: topic, userID: userID}
	tk := topicKey{wsID: workspaceID, topic: topic}

	h.mu.Lock()
	if _, exists := h.presence[pk]; !exists {
		h.mu.Unlock()
		return
	}
	for _, c := range h.userConns[userID] {
		if c.workspaceID != workspaceID {
			continue
		}
		c.mu.Lock()
		stillSub := c.topics[topic]
		c.mu.Unlock()
		if stillSub {
			h.mu.Unlock()
			return
		}
	}
	delete(h.presence, pk)
	if h.closed {
		h.mu.Unlock()
		return
	}
	frame, shouldSend := h.schedulePresenceBroadcastLocked(tk, now, wallNow)
	h.mu.Unlock()

	if shouldSend {
		h.broadcastEphemeral(workspaceID, topic, frame)
	}
}

// RevokeUser immediately closes all active WebSocket connections belonging to userID (e.g., password reset / deactivation).
func (h *Hub) RevokeUser(userID, reason string) int {
	if userID == "" {
		return 0
	}
	h.mu.Lock()
	var targets []*clientConn
	for _, c := range h.userConns[userID] {
		targets = append(targets, c)
	}
	h.mu.Unlock()
	if reason == "" {
		reason = "session revoked"
	}
	for _, c := range targets {
		c.closeWith(websocket.StatusPolicyViolation, reason)
	}
	return len(targets)
}

// RevokeSession immediately closes all active WebSocket connections bound to sessionID (e.g., logout).
func (h *Hub) RevokeSession(sessionID, reason string) int {
	if sessionID == "" {
		return 0
	}
	h.mu.Lock()
	var targets []*clientConn
	for _, c := range h.conns {
		if c.sessionID == sessionID {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	if reason == "" {
		reason = "session ended"
	}
	for _, c := range targets {
		c.closeWith(websocket.StatusNormalClosure, reason)
	}
	return len(targets)
}

// ValidateActiveSessions checks every active WebSocket connection against ValidateSession
// and workspace membership (fail closed), closing revoked/expired connections.
func (h *Hub) ValidateActiveSessions(ctx context.Context) int {
	h.mu.Lock()
	valSess := h.validateSession
	authTopic := h.authorizeTopic
	hasAuth := h.hasAuthTopic
	if valSess == nil && !hasAuth {
		h.mu.Unlock()
		return 0
	}
	targets := make([]*clientConn, 0, len(h.conns))
	for _, c := range h.conns {
		targets = append(targets, c)
	}
	h.mu.Unlock()

	closed := 0
	for _, c := range targets {
		if strings.HasPrefix(c.sessionID, "standalone:") {
			continue
		}
		if valSess != nil && c.sessionID != "" && !valSess(ctx, c.sessionID, c.userID) {
			c.closeWith(websocket.StatusPolicyViolation, "session revoked")
			closed++
			continue
		}
		if hasAuth && c.workspaceID != "" && !authTopic(ctx, c.userID, c.workspaceID, "tree:"+c.workspaceID) {
			c.closeWith(websocket.StatusPolicyViolation, "workspace access revoked")
			closed++
		}
	}
	return closed
}

func (h *Hub) invokeOnACLChanged(workspaceID, pageID string, aclEpoch int64) {
	h.mu.Lock()
	fn := h.onACLChanged
	h.mu.Unlock()
	if fn != nil {
		fn(workspaceID, pageID, aclEpoch)
	}
}

func (h *Hub) handleClusterACLFrame(f Frame) {
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if closed || f.WorkspaceID == "" {
		return
	}
	h.invokeOnACLChanged(f.WorkspaceID, f.PageID, f.ACLEpoch)
	h.applyLocalACLChanged(context.Background(), f.WorkspaceID, f.PageID, f.ACLEpoch)
}

// RevalidateWorkspace re-authorizes every subscribed topic on every connected client in workspaceID,
// notifies cluster peers via the Broker, and disconnects clients that lost workspace membership.
func (h *Hub) RevalidateWorkspace(ctx context.Context, workspaceID string, aclEpoch int64) int64 {
	return h.PublishACLChanged(ctx, workspaceID, "", aclEpoch)
}

// PublishACLChanged notifies local and cluster-wide subscribers of an ACL epoch change on pageID
// (or the entire workspace when pageID == ""), invokes the local ACL cache invalidation hook,
// and immediately revokes subscriptions or closes connections for any client no longer authorized.
func (h *Hub) PublishACLChanged(ctx context.Context, workspaceID, pageID string, aclEpoch int64) int64 {
	h.invokeOnACLChanged(workspaceID, pageID, aclEpoch)
	seq := h.applyLocalACLChanged(ctx, workspaceID, pageID, aclEpoch)
	if h.broker != nil && workspaceID != "" {
		_ = h.broker.Publish(ctx, aclClusterTopic, Frame{
			Type:        FrameACLChanged,
			Topic:       aclClusterTopic,
			WorkspaceID: workspaceID,
			PageID:      pageID,
			ACLEpoch:    aclEpoch,
		})
	}
	return seq
}

func (h *Hub) applyLocalACLChanged(ctx context.Context, workspaceID, pageID string, aclEpoch int64) int64 {
	if pageID == "" {
		return h.applyLocalWorkspaceACLChanged(ctx, workspaceID, aclEpoch)
	}
	return h.applyLocalPageACLChanged(ctx, workspaceID, pageID, aclEpoch)
}

func (h *Hub) applyLocalWorkspaceACLChanged(ctx context.Context, workspaceID string, aclEpoch int64) int64 {
	now := h.nowFn()
	treeTopic := "tree:" + workspaceID

	var targets []*clientConn
	var sinks []localSink

	h.mu.Lock()
	st := h.workspaces[workspaceID]
	if st == nil {
		st = &wsWorkspaceState{}
		h.workspaces[workspaceID] = st
	}
	st.seq++
	seq := st.seq
	treeFrame := Frame{
		Type:        FrameACLChanged,
		Seq:         seq,
		Topic:       treeTopic,
		WorkspaceID: workspaceID,
		ACLEpoch:    aclEpoch,
	}
	st.buffer = append(st.buffer, bufferedFrame{seq: seq, ts: now, frame: treeFrame})
	h.pruneBufferLocked(st, now)

	for _, c := range h.conns {
		if c.workspaceID == workspaceID {
			targets = append(targets, c)
		}
	}
	for _, s := range h.sinks {
		if s.workspaceID == workspaceID {
			sinks = append(sinks, s)
		}
	}
	h.mu.Unlock()

	for _, c := range targets {
		// If user lost workspace membership entirely, close socket immediately regardless of subscribed topics.
		if !h.authorizeTopic(ctx, c.userID, workspaceID, treeTopic) {
			c.closeWith(websocket.StatusPolicyViolation, "workspace access revoked")
			continue
		}
		c.mu.Lock()
		subbedTopics := make([]string, 0, len(c.topics))
		for t := range c.topics {
			subbedTopics = append(subbedTopics, t)
		}
		c.mu.Unlock()

		notifiedTree := false
		for _, t := range subbedTopics {
			if strings.HasPrefix(t, "page:") || strings.HasPrefix(t, "presence:") || strings.HasPrefix(t, "inbox:") {
				if !h.authorizeTopic(ctx, c.userID, workspaceID, t) {
					c.mu.Lock()
					wasPresent := c.topics[t]
					if wasPresent {
						delete(c.topics, t)
					}
					c.mu.Unlock()
					if wasPresent {
						h.releaseTopicRef(t)
					}
					if strings.HasPrefix(t, "page:") || strings.HasPrefix(t, "presence:") {
						h.removeUserPresenceIfUnconnected(workspaceID, t, c.userID)
					}
					c.enqueue(Frame{
						Type:        FrameACLChanged,
						Seq:         seq,
						Topic:       t,
						PageID:      strings.TrimPrefix(t, "page:"),
						WorkspaceID: workspaceID,
						ACLEpoch:    aclEpoch,
						Revoked:     true,
					})
				}
			} else if t == treeTopic {
				notifiedTree = true
			}
		}
		if notifiedTree {
			c.enqueue(treeFrame)
		}
	}
	for _, s := range sinks {
		s.emit(FrameACLChanged, treeFrame)
	}
	return seq
}

func (h *Hub) applyLocalPageACLChanged(ctx context.Context, workspaceID, pageID string, aclEpoch int64) int64 {
	topic := "page:" + pageID
	treeTopic := "tree:" + workspaceID
	now := h.nowFn()

	var targets []*clientConn
	var sinks []localSink

	h.mu.Lock()
	st := h.workspaces[workspaceID]
	if st == nil {
		st = &wsWorkspaceState{}
		h.workspaces[workspaceID] = st
	}
	st.seq++
	seq := st.seq
	baseFrame := Frame{
		Type:        FrameACLChanged,
		Seq:         seq,
		Topic:       topic,
		PageID:      pageID,
		WorkspaceID: workspaceID,
		ACLEpoch:    aclEpoch,
	}
	st.buffer = append(st.buffer, bufferedFrame{seq: seq, ts: now, frame: baseFrame})
	h.pruneBufferLocked(st, now)

	for _, c := range h.conns {
		if c.workspaceID == workspaceID {
			targets = append(targets, c)
		}
	}
	for _, s := range h.sinks {
		if s.workspaceID == workspaceID {
			sinks = append(sinks, s)
		}
	}
	h.mu.Unlock()

	for _, c := range targets {
		c.mu.Lock()
		wasSubbed := c.topics[topic]
		wasTreeSub := c.topics[treeTopic]
		c.mu.Unlock()
		if !wasSubbed && !wasTreeSub {
			continue
		}

		if wasSubbed {
			authorized := h.authorizeTopic(ctx, c.userID, workspaceID, topic)
			f := baseFrame
			if !authorized {
				c.mu.Lock()
				wasPresent := c.topics[topic]
				if wasPresent {
					delete(c.topics, topic)
				}
				c.mu.Unlock()
				if wasPresent {
					h.releaseTopicRef(topic)
				}
				h.removeUserPresenceIfUnconnected(workspaceID, topic, c.userID)
				f.Revoked = true
			}
			c.enqueue(f)
			continue
		}
		f := baseFrame
		f.Topic = treeTopic
		f.Revoked = !h.authorizeTopic(ctx, c.userID, workspaceID, topic)
		c.enqueue(f)
	}

	for _, s := range sinks {
		f := baseFrame
		f.Revoked = !h.authorizeTopic(ctx, s.userID, workspaceID, topic)
		s.emit(FrameACLChanged, f)
	}
	return seq
}

func (h *Hub) broadcastEphemeral(workspaceID, topic string, frame Frame) {
	h.deliverLocalFrame(workspaceID, topic, frame)
	h.publishToBroker(workspaceID, topic, frame)
}

func (h *Hub) deliverLocalFrame(workspaceID, topic string, frame Frame) {
	if topic == "" {
		topic = frame.Topic
	}
	if workspaceID == "" {
		workspaceID = frame.WorkspaceID
	}
	if frame.Topic == "" {
		frame.Topic = topic
	}

	var targets []*clientConn
	var sinks []localSink

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	for _, c := range h.conns {
		if workspaceID == "" || c.workspaceID == workspaceID {
			targets = append(targets, c)
		}
	}
	for _, s := range h.sinks {
		if workspaceID == "" || s.workspaceID == "" || s.workspaceID == workspaceID {
			sinks = append(sinks, s)
		}
	}
	h.mu.Unlock()

	for _, c := range targets {
		c.mu.Lock()
		subbed := c.topics[topic]
		c.mu.Unlock()
		if subbed {
			c.enqueue(frame)
		}
	}
	ev := frame.Type
	if ev == "" {
		ev = frame.Kind
	}
	for _, s := range sinks {
		wsID := workspaceID
		if wsID == "" {
			wsID = s.workspaceID
		}
		if h.authorizeTopic(context.Background(), s.userID, wsID, topic) {
			s.emit(ev, frame)
		}
	}
}

func (h *Hub) publishToBroker(workspaceID, topic string, frame Frame) {
	if h == nil || h.broker == nil || topic == "" {
		return
	}
	pub := frame
	if pub.Topic == "" {
		pub.Topic = topic
	}
	if pub.WorkspaceID == "" {
		pub.WorkspaceID = workspaceID
	}
	_ = h.broker.Publish(context.Background(), topic, pub)
}

func (h *Hub) applyTopicDelta(prevTopics, nextTopics map[string]bool) {
	if h == nil || h.broker == nil {
		return
	}
	type topicAction struct {
		topic string
		st    *brokerTopicSub
	}
	var actions []topicAction

	h.mu.Lock()
	for t := range nextTopics {
		if !prevTopics[t] {
			st := h.brokerSubs[t]
			if st == nil {
				st = &brokerTopicSub{}
				h.brokerSubs[t] = st
			}
			st.count++
			if st.count == 1 {
				actions = append(actions, topicAction{topic: t, st: st})
			}
		}
	}
	for t := range prevTopics {
		if !nextTopics[t] {
			if st := h.brokerSubs[t]; st != nil {
				if st.count > 0 {
					st.count--
				}
				if st.count == 0 {
					actions = append(actions, topicAction{topic: t, st: st})
				}
			}
		}
	}
	h.mu.Unlock()

	for _, a := range actions {
		h.reconcileBrokerSub(a.topic, a.st)
	}
}

func (h *Hub) releaseTopicRef(topic string) {
	h.releaseTopics([]string{topic})
}

func (h *Hub) releaseTopics(topics []string) {
	if h == nil || h.broker == nil || len(topics) == 0 {
		return
	}
	type topicAction struct {
		topic string
		st    *brokerTopicSub
	}
	var actions []topicAction

	h.mu.Lock()
	for _, t := range topics {
		st := h.brokerSubs[t]
		if st == nil {
			continue
		}
		if st.count > 0 {
			st.count--
		}
		if st.count == 0 {
			actions = append(actions, topicAction{topic: t, st: st})
		}
	}
	h.mu.Unlock()

	for _, a := range actions {
		h.reconcileBrokerSub(a.topic, a.st)
	}
}

func (h *Hub) reconcileBrokerSub(topic string, st *brokerTopicSub) {
	if h == nil || h.broker == nil || st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()

	h.mu.Lock()
	active := !h.closed && st.count > 0
	h.mu.Unlock()

	if active {
		if st.unsub != nil {
			return
		}
		unsub, err := h.broker.Subscribe(context.Background(), topic, func(f Frame) {
			h.deliverLocalFrame(f.WorkspaceID, topic, f)
		})
		if err != nil || unsub == nil {
			return
		}
		h.mu.Lock()
		stillActive := !h.closed && st.count > 0
		h.mu.Unlock()
		if !stillActive {
			unsub()
			h.mu.Lock()
			if st.count == 0 && st.unsub == nil && h.brokerSubs[topic] == st {
				delete(h.brokerSubs, topic)
			}
			h.mu.Unlock()
			return
		}
		st.unsub = unsub
		return
	}

	if st.unsub != nil {
		unsub := st.unsub
		st.unsub = nil
		unsub()
	}
	h.mu.Lock()
	if st.count == 0 && st.unsub == nil && h.brokerSubs[topic] == st {
		delete(h.brokerSubs, topic)
	}
	h.mu.Unlock()
}
