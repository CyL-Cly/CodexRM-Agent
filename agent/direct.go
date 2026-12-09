package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/internal/appserver"
	"github.com/CyL-Cly/CodexRM-Agent/internal/desktop"
	"github.com/CyL-Cly/CodexRM-Server/p2p"
	"github.com/CyL-Cly/CodexRM-Server/protocol"
	"github.com/CyL-Cly/CodexRM-Server/securechannel"
	"github.com/gorilla/websocket"
)

type sendEnvelope func(protocol.Envelope) error

func (send sendEnvelope) write(env protocol.Envelope) error {
	if send == nil {
		return errors.New("transport closed")
	}
	return send(env)
}

type directSession struct {
	id, client      string
	ctx             context.Context
	cancel          context.CancelFunc
	offer           chan protocol.P2PSignal
	ready, activate chan struct{}
	secureKey       *securechannel.Key
	persistent      bool
	created         time.Time
	out             chan []byte
	files           directFiles
	phoneFiles      directFiles
	// Protected by Agent.eventMu, which also serializes publications with switching.
	active  bool
	lease   time.Time
	lanAuth *lanAuthorization // independent LAN, not dependent on the RM socket
}

// Caller holds eventMu.
func (d *directSession) live(now time.Time) bool {
	if !d.active || (d.ctx != nil && d.ctx.Err() != nil) {
		return false
	}
	return d.persistent || now.Before(d.lease)
}

func (d *directSession) send(env protocol.Envelope) error {
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if len(b) > protocol.MaxEnvelopeSize {
		d.cancel()
		return errors.New("direct frame too large")
	}
	if d.ctx.Err() != nil {
		return d.ctx.Err()
	}
	select {
	case d.out <- b:
		return nil
	default:
		d.cancel()
		return errors.New("direct send queue full")
	}
}

const (
	relayEventQueueSlots = 256
	relayEventQueueBytes = 2 * protocol.MaxEnvelopeSize
	// Leave room for authoritative item/turn events and approval requests
	// even when the live stream gets ahead of the WebSocket writer.
	relayStreamingSlots = relayEventQueueSlots - 64
	relayStreamingBytes = relayEventQueueBytes - (8 << 20)
)

type relayEventQueue struct {
	conn          *websocket.Conn
	frames        chan []byte
	bytes         atomic.Int64
	droppedStream bool
	overflowed    bool
}

func newRelayEventQueue(conn *websocket.Conn) *relayEventQueue {
	return &relayEventQueue{conn: conn, frames: make(chan []byte, relayEventQueueSlots)}
}

// These are incremental previews; item/completed contains the authoritative
// item. Never classify JSON-RPC requests or other lifecycle events as previews.
func relayStreamingPreview(env protocol.Envelope) bool {
	if env.Type != protocol.TypeServerMessage {
		return false
	}
	var note struct {
		Method string
		ID     json.RawMessage
	}
	if json.Unmarshal(env.Message, &note) != nil || len(note.ID) != 0 {
		return false
	}
	switch note.Method {
	case "item/agentMessage/delta", "item/plan/delta", "item/reasoning/textDelta",
		"item/reasoning/summaryTextDelta", "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		return true
	default:
		return false
	}
}

// Called under Agent.eventMu so producers cannot consume each other's reserve.
func (q *relayEventQueue) enqueue(env protocol.Envelope) {
	if q.overflowed {
		return
	}
	if len(env.Message) > protocol.MaxEnvelopeSize {
		log.Print("discarded relay event exceeding the wire limit")
		return
	}
	env.Message, _ = protocol.WithoutInlineFiles(env.Message)
	frame, err := json.Marshal(env)
	if err != nil || len(frame) > protocol.MaxEnvelopeSize {
		log.Print("discarded relay event exceeding the wire limit")
		return
	}
	size := int64(len(frame))
	// Check the method only under pressure, not for every streamed token.
	if (len(q.frames) >= relayStreamingSlots || q.bytes.Load()+size > relayStreamingBytes) && relayStreamingPreview(env) {
		if !q.droppedStream {
			q.droppedStream = true
			log.Print("relay event queue busy: dropping excess streaming previews; preserving the connection")
		}
		return
	}
	if q.bytes.Add(size) <= relayEventQueueBytes {
		select {
		case q.frames <- frame:
			return
		default:
		}
	}
	q.bytes.Add(-size)
	// If a critical event cannot be queued, reconnect so clients refresh
	// their state rather than silently miss the event.
	q.overflowed = true
	log.Print("relay event queue full: reconnecting to resync critical events")
	_ = q.conn.Close()
}

func (a *Agent) writeRelayEvents(ctx context.Context, queue *relayEventQueue) {
	a.writeEncryptedRelayEvents(ctx, queue, nil)
}

func (a *Agent) writeEncryptedRelayEvents(ctx context.Context, queue *relayEventQueue, secured *encryptedRelay) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case frame := <-queue.frames:
			var err error
			if secured != nil {
				secured.publish(frame)
			} else {
				err = a.writeRelayFrame(queue.conn, frame)
			}
			queue.bytes.Add(-int64(len(frame)))
			if err != nil {
				return
			}
		}
	}
}

func (a *Agent) publishEvent(env protocol.Envelope) {
	if a.localEvent != nil {
		_ = a.localEvent.write(env)
		return
	}
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	queue := a.relayEvents
	delivered := 0
	for id, d := range a.direct {
		if d.live(time.Now()) && (env.ClientID == "" || env.ClientID == id) {
			if d.send(env) == nil {
				if env.ClientID != "" {
					return
				}
				env.SkipDirect = append(env.SkipDirect, d.id)
				if a.eventClients[id] {
					delivered++
				}
			}
		}
	}
	if env.ClientID == "" && a.eventClients != nil && delivered == len(a.eventClients) {
		return
	}
	if queue != nil {
		queue.enqueue(env)
	}
}

func (a *Agent) directSignalWithKey(ctx, appCtx context.Context, app *appserver.Client, conn *websocket.Conn, slots chan struct{}, env protocol.Envelope, key *securechannel.Key) {
	sig := env.P2P
	if sig == nil || sig.Version != protocol.P2PVersion {
		return
	}
	if sig.Kind == protocol.P2PKindDiagnoseStart {
		if env.ClientID == "" || len(sig.ID) != 36 || len(sig.STUN) == 0 || len(sig.STUN) > 4 {
			return
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				report := p2p.DiagnoseNAT(ctx, sig.STUN)
				if ctx.Err() != nil {
					return
				}
				result := protocol.P2P(protocol.P2PKindDiagnoseResult, sig.ID)
				result.NATResult = &report
				_ = a.write(conn, protocol.Envelope{Type: protocol.TypeP2P, ClientID: env.ClientID, P2P: result})
			}()
		default:
			// Do not block the WebSocket reader when the Agent is busy.
			return
		}
		return
	}
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	switch sig.Kind {
	case protocol.P2PKindRouting:
		a.eventClients = make(map[string]bool, len(sig.Clients))
		for _, id := range sig.Clients {
			a.eventClients[id] = true
		}
		return
	case protocol.P2PKindJoin:
		if a.eventClients != nil {
			a.eventClients[env.ClientID] = true
		}
		return
	case protocol.P2PKindLeave:
		delete(a.eventClients, env.ClientID)
		return
	}
	if env.ClientID == "" {
		return
	}
	d := a.direct[env.ClientID]
	if sig.Kind == protocol.P2PKindStart {
		if (d != nil && d.persistent && d.live(time.Now())) ||
			(sig.Persistent && (key == nil || !a.pairedKeyMatches(env.ClientID, *key))) {
			_ = a.write(conn, protocol.Envelope{Type: protocol.TypeP2P, ClientID: env.ClientID, P2P: protocol.P2P(protocol.P2PKindStop, sig.ID)})
			return
		}
		if d != nil {
			d.cancel()
			delete(a.direct, env.ClientID)
		}
		if len(a.direct) >= protocol.P2PMaxSessions {
			_ = a.write(conn, protocol.Envelope{Type: protocol.TypeP2P, ClientID: env.ClientID, P2P: protocol.P2P(protocol.P2PKindStop, sig.ID)})
			return
		}
		parent := ctx
		if sig.Persistent {
			parent = appCtx
		}
		life, cancel := context.WithCancel(parent)
		d = &directSession{id: sig.ID, client: env.ClientID, secureKey: key, persistent: sig.Persistent, created: time.Now(),
			ctx: life, cancel: cancel, offer: make(chan protocol.P2PSignal, 1), ready: make(chan struct{}, 1), activate: make(chan struct{}, 1), out: make(chan []byte, 8)}
		if a.direct == nil {
			a.direct = map[string]*directSession{}
		}
		a.direct[env.ClientID] = d
		go a.runDirect(ctx, app, conn, slots, d, *sig)
		return
	}
	if d == nil || d.lanAuth != nil || d.id != sig.ID {
		return
	}
	switch sig.Kind {
	case protocol.P2PKindOffer:
		if d.secureKey != nil && !securechannel.VerifyDirectPin(*d.secureKey, d.client, d.id, "client", sig.Pin, sig.PinMAC) {
			d.cancel()
			return
		}
		select {
		case d.offer <- *sig:
		default:
		}
	case protocol.P2PKindReady:
		select {
		case d.ready <- struct{}{}:
		default:
		}
	case protocol.P2PKindActivate:
		select {
		case d.activate <- struct{}{}:
		default:
		}
	case protocol.P2PKindLease:
		if !d.persistent && d.live(time.Now()) {
			d.lease = time.Now().Add(protocol.P2PLease)
		}
	case protocol.P2PKindStop:
		if d.persistent && d.active {
			return
		}
		delete(a.direct, d.client)
		d.cancel()
	}
}

func (a *Agent) runDirect(relayCtx context.Context, app *appserver.Client, conn *websocket.Conn, slots chan struct{}, d *directSession, start protocol.P2PSignal) {
	signal := func(sig *protocol.P2PSignal) error {
		return a.write(conn, protocol.Envelope{Type: protocol.TypeP2P, ClientID: d.client, P2P: sig})
	}
	stop := protocol.P2P(protocol.P2PKindStop, d.id)
	defer func() {
		a.cleanupDirect(d)
		_ = signal(stop)
	}()
	attempt, cancel := context.WithTimeout(d.ctx, protocol.P2PAttempt)
	defer cancel()
	stopRelayWatch := context.AfterFunc(relayCtx, cancel)
	defer stopRelayWatch()
	prepared, offer, err := p2p.Prepare(attempt, true, start)
	if err != nil {
		if errors.Is(err, p2p.ErrForceRelay) {
			log.Printf("p2p negotiate: staying on RM relay (forceRelay)")
			return
		}
		log.Printf("p2p negotiate: %v", err)
		return
	}
	defer prepared.Close()
	log.Printf("p2p prepare state=%s candidates=%d", prepared.State(), len(offer.Candidates))
	if d.secureKey != nil {
		offer.PinMAC = securechannel.SignDirectPin(*d.secureKey, d.client, d.id, "agent", offer.Pin)
	}
	if signal(offer) != nil {
		return
	}
	var remote protocol.P2PSignal
	select {
	case <-attempt.Done():
		return
	case remote = <-d.offer:
	}
	link, err := prepared.Connect(attempt, remote, d.ready, func() error { return signal(protocol.P2P(protocol.P2PKindReady, d.id)) })
	if err != nil {
		report := prepared.AttemptReport()
		reason := report.FailureCode()
		switch {
		case errors.Is(err, p2p.ErrDualUnpredictableNAT):
			reason = protocol.P2PReasonDualUnpredictableNAT
			stop.Reason = reason
		case errors.Is(err, p2p.ErrNoPeerCandidate):
			reason = "no_peer_candidate"
		}
		log.Printf("p2p negotiate failed: reason=%s detail=%s %s", reason, report.FailureCode(), report)
		return
	}
	if !p2p.DirectReady(prepared.State()) {
		log.Printf("p2p negotiate: control stream not ready, state=%s", prepared.State())
		return
	}
	log.Printf("p2p attempt: %s", prepared.AttemptReport())
	defer link.Close()
	select {
	case <-attempt.Done():
		return
	case <-d.activate:
	}
	a.eventMu.Lock()
	if a.direct[d.client] != d || attempt.Err() != nil || relayCtx.Err() != nil || signal(protocol.P2P(protocol.P2PKindActive, d.id)) != nil {
		a.eventMu.Unlock()
		return
	}
	d.active = true
	if !d.persistent {
		d.lease = time.Now().Add(protocol.P2PLease)
	}
	a.eventMu.Unlock()
	stopRelayWatch()
	cancel()
	path := link.Path()
	log.Printf("p2p direct active state=%s lan=%t ipv6=%t bound=%t channel=%s network=%s adapter=%s", prepared.State(), link.IsLAN(), link.IsIPv6(), link.UsesBoundSource(), path.Channel, path.Network, path.Adapter)
	a.serveDirectLink(app, slots, d, link, prepared.MarkRelay)
}

func (a *Agent) cleanupDirect(d *directSession) {
	d.cancel()
	d.files.close()
	a.closePhoneReader(d)
	a.clearDirectShares(d)
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	if a.direct[d.client] == d {
		delete(a.direct, d.client)
	}
}

func (a *Agent) directLive(d *directSession) bool {
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	return a.direct[d.client] == d && d.live(time.Now())
}

func (a *Agent) serveDirectLink(app *appserver.Client, slots chan struct{}, d *directSession, link *p2p.Link, markRelay func()) {
	stopTracking := desktop.TrackDirectPeer(d.ctx, a.cfg.DataDir, d.client)
	defer stopTracking()
	go link.WatchQuality(d.ctx)
	go a.serveDirectShares(d, link)
	go func() {
		<-d.ctx.Done()
		link.Close()
	}()
	go func() {
		defer d.cancel()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-d.ctx.Done():
				return
			case b := <-d.out:
				if !a.directLive(d) || link.Write(b) != nil {
					return
				}
			case <-tick.C:
				// A separate local CLI instance can also revoke the pairing key.
				if !a.directLive(d) || (d.persistent && (d.secureKey == nil || !a.pairedKeyMatches(d.client, *d.secureKey))) {
					return
				}
			}
		}
	}()
	for {
		b, err := link.Read()
		if err != nil {
			if fb := link.Fallback(); fb.LastReason != "" {
				if markRelay != nil {
					markRelay()
				}
				log.Printf("p2p direct: fallback to RM relay reason=%s auto=%d manual=%d", fb.LastReason, fb.AutoRelaySwitches, fb.ManualRelaySwitches)
			}
			return
		}
		var env protocol.Envelope
		if json.Unmarshal(b, &env) != nil || env.Type != protocol.TypeClientMessage || !json.Valid(env.Message) {
			return
		}
		if !a.directLive(d) {
			return
		}
		// The direct transport authenticates the socket, never the caller-supplied envelope.
		a.dispatch(d.ctx, app, d.send, slots, protocol.Envelope{Type: protocol.TypeClientMessage, ClientID: d.client, StreamID: env.StreamID, Message: env.Message}, d)
	}
}
