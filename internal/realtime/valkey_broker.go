package realtime

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"

	"git.packden.us/crueber/metis/internal/ids"
)

const (
	defaultValkeyChannelPrefix = "metis:rt:"
	valkeyLeasePrefix          = "metis:lease:"
	valkeyWatchCooldownPrefix  = "metis:watch_cd:"
	valkeyTicketPrefix         = "metis:wsticket:"
)

var (
	luaAcquireLease = valkey.NewLuaScript(`
local cur = redis.call('GET', KEYS[1])
if not cur or cur == ARGV[1] then
	redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
	return 1
end
return 0
`)
	luaRenewLease = valkey.NewLuaScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
	redis.call('PEXPIRE', KEYS[1], ARGV[2])
	return 1
end
return 0
`)
	luaReleaseLease = valkey.NewLuaScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
	return redis.call('DEL', KEYS[1])
end
return 0
`)
)

// ValkeyConfig configures a Valkey 8 realtime Broker connection.
type ValkeyConfig struct {
	Addr          string
	Password      string `json:"-"`
	DB            int
	TLS           bool
	ChannelPrefix string
}

// Validate checks ValkeyConfig invariants.
func (c ValkeyConfig) Validate() error {
	if strings.TrimSpace(c.Addr) == "" {
		return errors.New("realtime: valkey addr is required")
	}
	if c.DB < 0 {
		return fmt.Errorf("realtime: invalid valkey db %d (must be >= 0)", c.DB)
	}
	return nil
}

type valkeyClient interface {
	Publish(ctx context.Context, channel, payload string) error
	Receive(ctx context.Context, channel string, onMessage func(valkey.PubSubMessage)) error
	Unsubscribe(ctx context.Context, channel string) error
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	EvalInt(ctx context.Context, script *valkey.Lua, keys, args []string) (int64, error)
	Close()
}

type realValkeyClient struct {
	client valkey.Client
}

func (r *realValkeyClient) Publish(ctx context.Context, channel, payload string) error {
	return r.client.Do(ctx, r.client.B().Publish().Channel(channel).Message(payload).Build()).Error()
}

func (r *realValkeyClient) Receive(ctx context.Context, channel string, onMessage func(valkey.PubSubMessage)) error {
	return r.client.Receive(ctx, r.client.B().Subscribe().Channel(channel).Build(), onMessage)
}

func (r *realValkeyClient) Unsubscribe(ctx context.Context, channel string) error {
	return r.client.Do(ctx, r.client.B().Unsubscribe().Channel(channel).Build()).Error()
}

func (r *realValkeyClient) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	if ttl < time.Millisecond {
		ttl = time.Millisecond
	}
	err := r.client.Do(ctx, r.client.B().Set().Key(key).Value(value).Nx().Px(ttl).Build()).Error()
	if err == nil {
		return true, nil
	}
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	return false, err
}

func (r *realValkeyClient) EvalInt(ctx context.Context, script *valkey.Lua, keys, args []string) (int64, error) {
	return script.Exec(ctx, r.client, keys, args).AsInt64()
}

func (r *realValkeyClient) Close() {
	r.client.Close()
}

type valkeyEnvelope struct {
	OriginNodeID string `json:"origin_node_id"`
	Frame        Frame  `json:"frame"`
}

type valkeyTopicSub struct {
	channel  string
	cancel   context.CancelFunc
	handlers map[uint64]func(Frame)
}

// ValkeyBroker implements Broker on top of Valkey 8 Pub/Sub and atomic Lua/SET NX keys.
type ValkeyBroker struct {
	client       valkeyClient
	prefix       string
	originNodeID string

	rootCtx    context.Context
	rootCancel context.CancelFunc

	mu     sync.Mutex
	closed bool
	nextID uint64
	subs   map[string]*valkeyTopicSub
	wg     sync.WaitGroup
}

// NewValkeyBroker dials Valkey 8 using cfg and returns a ready ValkeyBroker.
func NewValkeyBroker(cfg ValkeyConfig) (*ValkeyBroker, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	opt := valkey.ClientOption{
		InitAddress: []string{strings.TrimSpace(cfg.Addr)},
		Password:    cfg.Password,
		SelectDB:    cfg.DB,
	}
	if cfg.TLS {
		opt.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	client, err := valkey.NewClient(opt)
	if err != nil {
		return nil, fmt.Errorf("realtime: connect valkey: %w", err)
	}
	return newValkeyBrokerWithClient(&realValkeyClient{client: client}, cfg.ChannelPrefix), nil
}

func newValkeyBrokerWithClient(client valkeyClient, prefix string) *ValkeyBroker {
	if strings.TrimSpace(prefix) == "" {
		prefix = defaultValkeyChannelPrefix
	}
	rootCtx, rootCancel := context.WithCancel(context.Background())
	return &ValkeyBroker{
		client:       client,
		prefix:       prefix,
		originNodeID: ids.New(),
		rootCtx:      rootCtx,
		rootCancel:   rootCancel,
		subs:         make(map[string]*valkeyTopicSub),
	}
}

func (b *ValkeyBroker) channelName(topic string) string {
	return b.prefix + topic
}

func (b *ValkeyBroker) isClosed() bool {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	return closed
}

// Publish serializes frame in an origin-tagged envelope and publishes it to Valkey.
func (b *ValkeyBroker) Publish(ctx context.Context, topic string, frame Frame) error {
	if topic == "" {
		return errors.New("realtime: topic is required")
	}
	if b.isClosed() {
		return ErrBrokerClosed
	}
	raw, err := json.Marshal(valkeyEnvelope{
		OriginNodeID: b.originNodeID,
		Frame:        frame,
	})
	if err != nil {
		return err
	}
	return b.client.Publish(ctx, b.channelName(topic), string(raw))
}

// Subscribe registers a refcounted handler for topic, maintaining a single active
// Valkey SUBSCRIBE loop per subscribed channel (0->1 subscribes, 1->0 unsubscribes).
func (b *ValkeyBroker) Subscribe(_ context.Context, topic string, handler func(Frame)) (func(), error) {
	if topic == "" || handler == nil {
		return nil, errors.New("realtime: topic and handler are required")
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, ErrBrokerClosed
	}
	b.nextID++
	subID := b.nextID

	entry := b.subs[topic]
	startLoop := false
	var subCtx context.Context
	if entry == nil {
		var subCancel context.CancelFunc
		subCtx, subCancel = context.WithCancel(b.rootCtx)
		entry = &valkeyTopicSub{
			channel:  b.channelName(topic),
			cancel:   subCancel,
			handlers: make(map[uint64]func(Frame)),
		}
		b.subs[topic] = entry
		startLoop = true
	}
	entry.handlers[subID] = handler
	ch := entry.channel
	b.mu.Unlock()

	if startLoop {
		b.wg.Add(1)
		go b.runChannelLoop(topic, ch, subCtx)
	}

	var unsubOnce sync.Once
	return func() {
		unsubOnce.Do(func() {
			var cancel context.CancelFunc
			var unsubCh string

			b.mu.Lock()
			cur := b.subs[topic]
			if cur == entry {
				delete(cur.handlers, subID)
				if len(cur.handlers) == 0 {
					delete(b.subs, topic)
					cancel = cur.cancel
					unsubCh = cur.channel
				}
			}
			closed := b.closed
			b.mu.Unlock()

			if cancel != nil {
				cancel()
			}
			if unsubCh != "" && !closed {
				uctx, ucancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = b.client.Unsubscribe(uctx, unsubCh)
				ucancel()
			}
		})
	}, nil
}

func (b *ValkeyBroker) runChannelLoop(topic, channel string, subCtx context.Context) {
	defer b.wg.Done()
	for {
		if subCtx.Err() != nil || b.isClosed() {
			return
		}
		err := b.client.Receive(subCtx, channel, func(msg valkey.PubSubMessage) {
			b.dispatchMessage(topic, msg.Message)
		})
		if err == nil || subCtx.Err() != nil || b.isClosed() {
			return
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-subCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (b *ValkeyBroker) dispatchMessage(topic, payload string) {
	var env valkeyEnvelope
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		return
	}
	if env.OriginNodeID != "" && env.OriginNodeID == b.originNodeID {
		return
	}

	b.mu.Lock()
	entry := b.subs[topic]
	if entry == nil || len(entry.handlers) == 0 {
		b.mu.Unlock()
		return
	}
	handlers := make([]func(Frame), 0, len(entry.handlers))
	for _, fn := range entry.handlers {
		handlers = append(handlers, fn)
	}
	b.mu.Unlock()

	for _, fn := range handlers {
		fn(env.Frame)
	}
}

// AcquireLease atomically acquires or re-acquires key for owner with ttl milliseconds.
func (b *ValkeyBroker) AcquireLease(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	if key == "" || owner == "" {
		return false, errors.New("realtime: lease key and owner are required")
	}
	if ttl <= 0 {
		return false, errors.New("realtime: lease ttl must be positive")
	}
	if b.isClosed() {
		return false, ErrBrokerClosed
	}
	ms := ttlMilliseconds(ttl)
	n, err := b.client.EvalInt(ctx, luaAcquireLease, []string{valkeyLeasePrefix + key}, []string{owner, strconv.FormatInt(ms, 10)})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RenewLease atomically extends key's TTL iff it is currently held by owner.
func (b *ValkeyBroker) RenewLease(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	if key == "" || owner == "" {
		return false, errors.New("realtime: lease key and owner are required")
	}
	if ttl <= 0 {
		return false, errors.New("realtime: lease ttl must be positive")
	}
	if b.isClosed() {
		return false, ErrBrokerClosed
	}
	ms := ttlMilliseconds(ttl)
	n, err := b.client.EvalInt(ctx, luaRenewLease, []string{valkeyLeasePrefix + key}, []string{owner, strconv.FormatInt(ms, 10)})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ReleaseLease atomically deletes key iff it is currently held by owner.
func (b *ValkeyBroker) ReleaseLease(ctx context.Context, key, owner string) error {
	if key == "" || owner == "" {
		return errors.New("realtime: lease key and owner are required")
	}
	if b.isClosed() {
		return ErrBrokerClosed
	}
	_, err := b.client.EvalInt(ctx, luaReleaseLease, []string{valkeyLeasePrefix + key}, []string{owner})
	return err
}

// AllowWatchNotify acquires a per-(pageID, userID) NX PX cooldown key so rapid edits debounce.
func (b *ValkeyBroker) AllowWatchNotify(ctx context.Context, pageID, userID string, cooldown time.Duration) (bool, error) {
	if pageID == "" || userID == "" {
		return false, errors.New("realtime: pageID and userID are required")
	}
	if cooldown <= 0 {
		return true, nil
	}
	if b.isClosed() {
		return false, ErrBrokerClosed
	}
	if cooldown < time.Millisecond {
		cooldown = time.Millisecond
	}
	return b.client.SetNX(ctx, valkeyWatchCooldownPrefix+pageID+":"+userID, "1", cooldown)
}

// ConsumeTicket atomically claims ticketID across all cluster replicas via Valkey SET NX PX.
func (b *ValkeyBroker) ConsumeTicket(ctx context.Context, ticketID string, ttl time.Duration) (bool, error) {
	if ticketID == "" {
		return false, errors.New("realtime: ticketID is required")
	}
	if b.isClosed() {
		return false, ErrBrokerClosed
	}
	if ttl < time.Millisecond {
		ttl = time.Millisecond
	}
	return b.client.SetNX(ctx, valkeyTicketPrefix+ticketID, "1", ttl)
}

// Close cancels all active subscription loops, closes the Valkey client, and waits for goroutines.
func (b *ValkeyBroker) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	cancels := make([]context.CancelFunc, 0, len(b.subs))
	for _, entry := range b.subs {
		if entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
		}
	}
	clear(b.subs)
	b.mu.Unlock()

	b.rootCancel()
	for _, cancel := range cancels {
		cancel()
	}
	b.client.Close()
	b.wg.Wait()
	return nil
}

func ttlMilliseconds(d time.Duration) int64 {
	ms := d.Milliseconds()
	if ms < 1 {
		return 1
	}
	return ms
}
