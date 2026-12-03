package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dn-11/11dog/internal/config"
	"github.com/dn-11/11dog/internal/dn11"
	"github.com/dn-11/11dog/internal/model"
	"github.com/dn-11/11dog/internal/mq"
	"github.com/dn-11/11dog/internal/mq/nats"
	"github.com/google/uuid"
)

const (
	continuousIntervalSec = 1
	defaultProbeTimeoutMs = 15000
	tracerouteTimeoutMs   = 40000
	fixedDN11DNSServer    = "172.16.255.53"
)

var (
	ErrInvalidRequest   = errors.New("invalid task request")
	ErrNoNodesAvailable = errors.New("no matching online nodes available")
	ErrTaskNotFound     = errors.New("task not found")
)

type taskRecord struct {
	mu          sync.Mutex
	snapshot    *model.TaskSnapshot
	done        bool
	unsub       func()
	subscribers map[chan *model.TaskEvent]struct{}
}

// Orchestrator validates diagnostic tasks, dispatches them through the MQ buffer,
// aggregates live results into task snapshots, and exposes Prometheus metrics.
type Orchestrator struct {
	cfg       *config.ServerConfig
	broker    mq.Broker
	hub       *Hub
	dn11Reg   *dn11.Registry
	policyMgr *TargetPolicyManager

	mu    sync.RWMutex
	tasks map[string]*taskRecord

	tasksCreatedTotal      atomic.Int64
	subtasksEnqueuedTotal  atomic.Int64
	subtasksOverloadTotal  atomic.Int64
	subtasksExpiredTotal   atomic.Int64
	subtasksCompletedTotal atomic.Int64
}

// NewOrchestrator constructs a task orchestrator wired to Hub and Broker.
func NewOrchestrator(cfg *config.ServerConfig, broker *nats.Broker, hub *Hub, dn11Reg *dn11.Registry) (*Orchestrator, error) {
	policyMgr, err := NewTargetPolicyManager(context.Background(), hub.store, cfg)
	if err != nil {
		return nil, fmt.Errorf("init target policy manager: %w", err)
	}
	if broker != nil {
		policyMgr.AttachNATS(broker.Conn())
	}
	o := &Orchestrator{
		cfg:       cfg,
		broker:    broker,
		hub:       hub,
		dn11Reg:   dn11Reg,
		policyMgr: policyMgr,
		tasks:     make(map[string]*taskRecord),
	}
	return o, nil
}

// TargetPolicy returns the in-memory cached target restriction policy manager.
func (o *Orchestrator) TargetPolicy() *TargetPolicyManager {
	return o.policyMgr
}

// StartReaper periodically prunes expired task snapshots from memory.
func (o *Orchestrator) StartReaper(ctx context.Context) {
	ttl := time.Duration(o.cfg.Limits.TaskHistoryTTLSec) * time.Second
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cutoffMs := time.Now().Add(-ttl).UnixMilli()
				o.mu.Lock()
				for id, rec := range o.tasks {
					rec.mu.Lock()
					expired := rec.done && rec.snapshot.CreatedUnixMs < cutoffMs
					unsub := rec.unsub
					rec.mu.Unlock()
					if expired {
						if unsub != nil {
							unsub()
						}
						delete(o.tasks, id)
					}
				}
				o.mu.Unlock()
			}
		}
	}()
}

func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (o *Orchestrator) validateAndNormalize(req *model.CreateTaskRequest) (uint32, error) {
	if !req.Type.IsValid() {
		return 0, fmt.Errorf("%w: unsupported probe type %q", ErrInvalidRequest, req.Type)
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "single"
	}
	if mode != "single" && mode != "continuous" {
		return 0, fmt.Errorf("%w: unsupported mode %q (must be single or continuous)", ErrInvalidRequest, req.Mode)
	}
	req.Mode = mode
	if req.Mode == "continuous" && req.Type != model.ProbePing && req.Type != model.ProbeTcping {
		return 0, fmt.Errorf("%w: continuous mode is not supported for probe type %q", ErrInvalidRequest, req.Type)
	}

	req.Target = strings.TrimSpace(req.Target)
	if req.Target == "" {
		return 0, fmt.Errorf("%w: target is required", ErrInvalidRequest)
	}
	if len(req.Target) > o.cfg.Limits.MaxTargetLen {
		return 0, fmt.Errorf("%w: target exceeds maximum length %d", ErrInvalidRequest, o.cfg.Limits.MaxTargetLen)
	}
	for _, r := range req.Target {
		if r < 0x20 || r == 0x7f {
			return 0, fmt.Errorf("%w: target contains invalid control characters", ErrInvalidRequest)
		}
	}

	if req.Type != model.ProbeTcping && req.Params.Tcping != nil {
		return 0, fmt.Errorf("%w: params.tcping is only valid for tcping probes", ErrInvalidRequest)
	}
	if req.Type != model.ProbeHTTP && req.Params.HTTP != nil {
		return 0, fmt.Errorf("%w: params.http is only valid for http probes", ErrInvalidRequest)
	}
	if req.Type != model.ProbeDNS && req.Params.DNS != nil {
		return 0, fmt.Errorf("%w: params.dns is only valid for dns probes", ErrInvalidRequest)
	}

	if req.Type == model.ProbeHTTP {
		rawURL := req.Target
		if !strings.Contains(rawURL, "://") {
			lower := strings.ToLower(rawURL)
			if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "data:") ||
				strings.HasPrefix(lower, "vbscript:") || strings.HasPrefix(lower, "file:") ||
				strings.HasPrefix(lower, "about:") {
				return 0, fmt.Errorf("%w: invalid http url %q", ErrInvalidRequest, req.Target)
			}
			rawURL = "http://" + rawURL
		}
		u, err := url.Parse(rawURL)
		if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) ||
			u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
			return 0, fmt.Errorf("%w: invalid http url %q", ErrInvalidRequest, req.Target)
		}
		if port := u.Port(); port != "" {
			p, perr := strconv.Atoi(port)
			if perr != nil || p < 1 || p > 65535 {
				return 0, fmt.Errorf("%w: invalid http url port %q", ErrInvalidRequest, port)
			}
		}
		u.Scheme = strings.ToLower(u.Scheme)
		req.Target = u.String()
	}

	host := extractTargetHost(req.Target)
	if host == "" {
		return 0, fmt.Errorf("%w: unable to extract host from target", ErrInvalidRequest)
	}
	trimmedHost := strings.TrimSuffix(host, ".")
	if addr, err := netip.ParseAddr(trimmedHost); err == nil {
		if !addr.Is4() {
			return 0, fmt.Errorf("%w: DN11 暂不支持 IPv6 地址探测", ErrInvalidRequest)
		}
	} else if isNonCanonicalIPv4Literal(trimmedHost) {
		return 0, fmt.Errorf("%w: 不支持的非标准 IPv4 地址格式 %q", ErrInvalidRequest, trimmedHost)
	}

	timeoutMs := uint32(defaultProbeTimeoutMs)

	switch req.Type {
	case model.ProbePing:
		// Single check and packet size are hardcoded in the ping probe.

	case model.ProbeTcping:
		if req.Params.Tcping == nil {
			req.Params.Tcping = &model.TcpingParams{}
		}
		if req.Params.Tcping.Port == 0 || req.Params.Tcping.Port > 65535 {
			return 0, fmt.Errorf("%w: tcping port must be between 1 and 65535", ErrInvalidRequest)
		}

	case model.ProbeHTTP:
		if req.Params.HTTP == nil {
			req.Params.HTTP = &model.HTTPParams{}
		}
		if req.Params.HTTP.Method == "" {
			req.Params.HTTP.Method = "GET"
		}
		req.Params.HTTP.Method = strings.ToUpper(req.Params.HTTP.Method)
		if req.Params.HTTP.Method != "GET" && req.Params.HTTP.Method != "HEAD" {
			return 0, fmt.Errorf("%w: http method must be GET or HEAD", ErrInvalidRequest)
		}

	case model.ProbeTraceroute:
		timeoutMs = tracerouteTimeoutMs

	case model.ProbeDNS:
		if req.Params.DNS == nil {
			req.Params.DNS = &model.DNSParams{}
		}
		rt := strings.ToUpper(strings.TrimSpace(req.Params.DNS.RecordType))
		if rt == "" {
			rt = "A"
		}
		switch rt {
		case "A", "CNAME", "MX", "TXT", "NS", "PTR", "SOA":
		default:
			return 0, fmt.Errorf("%w: unsupported dns record type %q", ErrInvalidRequest, rt)
		}
		req.Params.DNS.RecordType = rt

		dnsServer := strings.TrimSpace(req.Params.DNS.DNSServer)
		if dnsServer == "" {
			req.Params.DNS.DNSServer = fixedDN11DNSServer
		} else {
			addr, err := netip.ParseAddr(dnsServer)
			if err != nil || !addr.Is4() {
				return 0, fmt.Errorf("%w: dns_server must be a valid IPv4 address", ErrInvalidRequest)
			}
			if o.policyMgr != nil {
				if err := o.policyMgr.CheckIP(addr, "DNS 服务器 IP"); err != nil {
					return 0, err
				}
			}
			req.Params.DNS.DNSServer = addr.String()
		}
	}

	// Enforce global target restrictions (domain wildcards & CIDRs) from in-memory cache.
	if o.policyMgr != nil {
		if err := o.policyMgr.CheckTarget(req.Target); err != nil {
			return 0, err
		}
	}

	return timeoutMs, nil
}

func (o *Orchestrator) selectTargetNodes(req model.CreateTaskRequest) []model.NodeInfo {
	allNodes := o.hub.ListNodes()
	nodeIDSet := make(map[uuid.UUID]struct{}, len(req.NodeIDs))
	for _, id := range req.NodeIDs {
		nodeIDSet[id] = struct{}{}
	}
	regionSet := make(map[string]struct{}, len(req.Regions))
	for _, r := range req.Regions {
		regionSet[r] = struct{}{}
	}
	groupSet := make(map[string]struct{}, len(req.Groups))
	for _, g := range req.Groups {
		groupSet[g] = struct{}{}
	}

	selected := make([]model.NodeInfo, 0, len(allNodes))
	for _, n := range allNodes {
		if !n.Enabled || n.Status != "online" {
			continue
		}
		if !nodeSupports(n.Capabilities, req.Type) {
			continue
		}
		if len(nodeIDSet) > 0 {
			if _, ok := nodeIDSet[n.ID]; !ok {
				continue
			}
		} else {
			if len(regionSet) > 0 {
				if _, ok := regionSet[n.Region]; !ok {
					continue
				}
			}
			if len(groupSet) > 0 {
				if _, ok := groupSet[n.Group]; !ok {
					continue
				}
			}
		}
		selected = append(selected, n)
	}
	return selected
}

func nodeSupports(caps []model.ProbeType, t model.ProbeType) bool {
	if len(caps) == 0 {
		return true
	}
	for _, c := range caps {
		if c == t {
			return true
		}
	}
	return false
}

// CreateTask creates a multi-node task and enqueues per-node subtasks into the MQ layer.
func (o *Orchestrator) CreateTask(ctx context.Context, req model.CreateTaskRequest) (*model.TaskSnapshot, error) {
	timeoutMs, err := o.validateAndNormalize(&req)
	if err != nil {
		return nil, err
	}

	nodes := o.selectTargetNodes(req)
	if len(nodes) == 0 {
		return nil, ErrNoNodesAvailable
	}

	taskID := newID()
	now := time.Now()
	queueTTL := time.Duration(o.cfg.NATS.TaskTTLSec) * time.Second
	if queueTTL < time.Duration(timeoutMs)*time.Millisecond+10*time.Second {
		queueTTL = time.Duration(timeoutMs)*time.Millisecond + 15*time.Second
	}
	deadline := now.Add(queueTTL)

	snapshot := &model.TaskSnapshot{
		TaskID:         taskID,
		Type:           req.Type,
		Target:         req.Target,
		Params:         req.Params,
		CreatedUnixMs:  now.UnixMilli(),
		DeadlineUnixMs: deadline.UnixMilli(),
		TotalNodes:     len(nodes),
		Results:        make(map[uuid.UUID]*model.NodeTaskResult, len(nodes)),
	}

	subtasks := make([]*mq.QueuedSubtask, 0, len(nodes))
	for _, n := range nodes {
		subtaskID := taskID + "_" + n.ID.String()
		snapshot.Results[n.ID] = &model.NodeTaskResult{
			TaskID:    taskID,
			SubtaskID: subtaskID,
			NodeID:    n.ID,
			NodeName:  n.Name,
			Region:    n.Region,
			Group:     n.Group,
			NodeASN:   n.ASN,
			Type:      req.Type,
			Status:    model.StatusQueued,
		}
		subtasks = append(subtasks, &mq.QueuedSubtask{
			TaskID:    taskID,
			SubtaskID: subtaskID,
			NodeID:    n.ID,
			Type:      req.Type,
			Target:    req.Target,
			TimeoutMs: timeoutMs,
			Params:    req.Params,
			CreatedAt: now,
			Deadline:  deadline,
		})
	}

	ch, unsub, err := o.broker.SubscribeResult(context.Background(), taskID)
	if err != nil {
		return nil, fmt.Errorf("subscribe task results: %w", err)
	}

	rec := &taskRecord{
		snapshot:    snapshot,
		unsub:       unsub,
		subscribers: make(map[chan *model.TaskEvent]struct{}),
	}
	o.mu.Lock()
	o.tasks[taskID] = rec
	o.mu.Unlock()
	o.tasksCreatedTotal.Add(1)

	go o.trackTaskEvents(rec, ch, deadline)

	// Enqueue per-node subtasks into MQ buffer.
	for _, st := range subtasks {
		if err := o.broker.EnqueueTask(ctx, st.NodeID, st); err != nil {
			status := model.StatusError
			errMsg := err.Error()
			if errors.Is(err, mq.ErrQueueFull) {
				status = model.StatusOverloaded
				errMsg = "节点繁忙，请稍后再试"
				o.subtasksOverloadTotal.Add(1)
			}
			n := snapshot.Results[st.NodeID]
			_ = o.broker.PublishResult(context.Background(), &model.TaskEvent{
				EventType: "result",
				TaskID:    taskID,
				SubtaskID: st.SubtaskID,
				NodeID:    st.NodeID,
				Type:      req.Type,
				Status:    status,
				Result: &model.NodeTaskResult{
					TaskID:         taskID,
					SubtaskID:      st.SubtaskID,
					NodeID:         st.NodeID,
					NodeName:       n.NodeName,
					Region:         n.Region,
					Group:          n.Group,
					NodeASN:        n.NodeASN,
					Type:           req.Type,
					Status:         status,
					ErrorMessage:   errMsg,
					FinishedUnixMs: time.Now().UnixMilli(),
				},
			})
			continue
		}
		o.subtasksEnqueuedTotal.Add(1)
	}

	return o.cloneSnapshot(rec), nil
}

func (o *Orchestrator) trackTaskEvents(rec *taskRecord, ch <-chan *model.TaskEvent, deadline time.Time) {
	waitDur := time.Until(deadline) + 10*time.Second
	if waitDur < 15*time.Second {
		waitDur = 15 * time.Second
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.EventType == "done" {
				return
			}
			allDone := o.applyEvent(rec, ev)
			if allDone {
				rec.mu.Lock()
				rec.done = true
				unsub := rec.unsub
				rec.unsub = nil
				snap := cloneSnapshotLocked(rec)
				doneEv := &model.TaskEvent{
					EventType: "done",
					TaskID:    snap.TaskID,
					Snapshot:  snap,
				}
				broadcastLocked(rec, doneEv)
				closeSubscribersLocked(rec)
				rec.mu.Unlock()
				_ = o.broker.PublishResult(context.Background(), doneEv)
				if unsub != nil {
					unsub()
				}
				return
			}
		case <-timer.C:
			// Mark any still-unfinished nodes as timed out.
			nowMs := time.Now().UnixMilli()
			rec.mu.Lock()
			for _, res := range rec.snapshot.Results {
				if !res.Status.IsTerminal() {
					res.Status = model.StatusTimeout
					res.ErrorMessage = "任务全局等待超时"
					res.FinishedUnixMs = nowMs
				}
			}
			recomputeCounters(rec.snapshot)
			rec.done = true
			unsub := rec.unsub
			rec.unsub = nil
			snap := cloneSnapshotLocked(rec)
			doneEv := &model.TaskEvent{
				EventType: "done",
				TaskID:    snap.TaskID,
				Snapshot:  snap,
			}
			broadcastLocked(rec, doneEv)
			closeSubscribersLocked(rec)
			rec.mu.Unlock()
			if unsub != nil {
				unsub()
			}
			_ = o.broker.PublishResult(context.Background(), doneEv)
			return
		}
	}
}

func broadcastLocked(rec *taskRecord, ev *model.TaskEvent) {
	for ch := range rec.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

func closeSubscribersLocked(rec *taskRecord) {
	for ch := range rec.subscribers {
		delete(rec.subscribers, ch)
		close(ch)
	}
}

func (o *Orchestrator) applyEvent(rec *taskRecord, ev *model.TaskEvent) bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()

	cur, ok := rec.snapshot.Results[ev.NodeID]
	if !ok {
		return false
	}

	var outEv *model.TaskEvent

	switch ev.EventType {
	case "progress":
		if cur.Status.IsTerminal() {
			return rec.snapshot.CompletedNodes >= rec.snapshot.TotalNodes
		}
		if ev.Status != "" {
			cur.Status = ev.Status
		}
		if ev.ResolvedIP != "" && cur.ResolvedIP == "" {
			cur.ResolvedIP = ev.ResolvedIP
			if o.dn11Reg != nil && cur.ResolvedDN11 == nil {
				cur.ResolvedDN11 = o.dn11Reg.Lookup(cur.ResolvedIP)
			}
		}
		var outProgress *model.ProgressPayload
		if ev.Progress != nil && ev.Progress.TracerouteHop != nil {
			if cur.Traceroute == nil {
				cur.Traceroute = &model.TracerouteResult{}
			}
			hop := cloneTracerouteHop(*ev.Progress.TracerouteHop)
			if hop.IP != "" && hop.DN11 == nil && o.dn11Reg != nil {
				hop.DN11 = o.dn11Reg.Lookup(hop.IP)
			}
			replaced := false
			for i := range cur.Traceroute.Hops {
				if cur.Traceroute.Hops[i].Hop == hop.Hop {
					cur.Traceroute.Hops[i] = hop
					replaced = true
					break
				}
			}
			if !replaced {
				cur.Traceroute.Hops = append(cur.Traceroute.Hops, hop)
				sort.Slice(cur.Traceroute.Hops, func(i, j int) bool {
					return cur.Traceroute.Hops[i].Hop < cur.Traceroute.Hops[j].Hop
				})
			}
			hopCopy := cloneTracerouteHop(hop)
			outProgress = &model.ProgressPayload{TracerouteHop: &hopCopy}
		}
		if ev.Progress != nil && ev.Progress.PingPacket != nil {
			if cur.Ping == nil {
				cur.Ping = &model.PingResult{}
			}
			pkt := *ev.Progress.PingPacket
			cur.Ping.Packets = append(cur.Ping.Packets, pkt)
			if pkt.ReplyIP != "" && cur.ResolvedIP == "" {
				cur.ResolvedIP = pkt.ReplyIP
				if o.dn11Reg != nil && cur.ResolvedDN11 == nil {
					cur.ResolvedDN11 = o.dn11Reg.Lookup(cur.ResolvedIP)
				}
			}
			if outProgress == nil {
				outProgress = &model.ProgressPayload{}
			}
			pktCopy := pkt
			outProgress.PingPacket = &pktCopy
		}
		outEv = &model.TaskEvent{
			EventType:    "progress",
			TaskID:       ev.TaskID,
			SubtaskID:    ev.SubtaskID,
			NodeID:       ev.NodeID,
			Type:         cur.Type,
			Status:       cur.Status,
			ResolvedIP:   cur.ResolvedIP,
			ResolvedDN11: cloneDN11Match(cur.ResolvedDN11),
			Progress:     outProgress,
		}

	case "result":
		if cur.Status.IsTerminal() {
			return rec.snapshot.CompletedNodes >= rec.snapshot.TotalNodes
		}
		if ev.Result != nil {
			copied := cloneNodeTaskResult(ev.Result)
			if copied.NodeName == "" {
				copied.NodeName = cur.NodeName
			}
			if copied.Region == "" {
				copied.Region = cur.Region
			}
			if copied.Group == "" {
				copied.Group = cur.Group
			}
			if copied.NodeASN == 0 {
				copied.NodeASN = cur.NodeASN
			}
			if copied.Type == "" {
				copied.Type = cur.Type
			}
			if o.dn11Reg != nil {
				if copied.ResolvedIP != "" && copied.ResolvedDN11 == nil {
					copied.ResolvedDN11 = o.dn11Reg.Lookup(copied.ResolvedIP)
				}
				if copied.Traceroute != nil {
					for i := range copied.Traceroute.Hops {
						if copied.Traceroute.Hops[i].IP != "" && copied.Traceroute.Hops[i].DN11 == nil {
							copied.Traceroute.Hops[i].DN11 = o.dn11Reg.Lookup(copied.Traceroute.Hops[i].IP)
						}
					}
				}
			}
			rec.snapshot.Results[ev.NodeID] = copied
			if copied.Status.IsTerminal() {
				switch copied.Status {
				case model.StatusExpired:
					o.subtasksExpiredTotal.Add(1)
				case model.StatusOverloaded:
					o.subtasksOverloadTotal.Add(1)
				default:
					o.subtasksCompletedTotal.Add(1)
				}
			}
			resCopy := cloneNodeTaskResult(copied)
			outEv = &model.TaskEvent{
				EventType:    "result",
				TaskID:       ev.TaskID,
				SubtaskID:    ev.SubtaskID,
				NodeID:       ev.NodeID,
				Type:         copied.Type,
				Status:       copied.Status,
				ResolvedIP:   copied.ResolvedIP,
				ResolvedDN11: cloneDN11Match(copied.ResolvedDN11),
				Result:       resCopy,
			}
		} else {
			cur.Status = ev.Status
			cur.FinishedUnixMs = time.Now().UnixMilli()
			if cur.Status.IsTerminal() {
				switch cur.Status {
				case model.StatusExpired:
					o.subtasksExpiredTotal.Add(1)
				case model.StatusOverloaded:
					o.subtasksOverloadTotal.Add(1)
				default:
					o.subtasksCompletedTotal.Add(1)
				}
			}
			resCopy := cloneNodeTaskResult(cur)
			outEv = &model.TaskEvent{
				EventType:    "result",
				TaskID:       ev.TaskID,
				SubtaskID:    ev.SubtaskID,
				NodeID:       ev.NodeID,
				Type:         cur.Type,
				Status:       cur.Status,
				ResolvedIP:   cur.ResolvedIP,
				ResolvedDN11: cloneDN11Match(cur.ResolvedDN11),
				Result:       resCopy,
			}
		}
	}

	recomputeCounters(rec.snapshot)
	if outEv != nil {
		broadcastLocked(rec, outEv)
	}
	return rec.snapshot.CompletedNodes >= rec.snapshot.TotalNodes
}

func recomputeCounters(snap *model.TaskSnapshot) {
	completed := 0
	overloaded := 0
	anyCancelled := false
	for _, r := range snap.Results {
		if r.Status.IsTerminal() {
			completed++
		}
		if r.Status == model.StatusOverloaded {
			overloaded++
		}
		if r.Status == model.StatusCancelled {
			anyCancelled = true
		}
	}
	snap.CompletedNodes = completed
	snap.OverloadedNodes = overloaded
	if completed >= snap.TotalNodes && !anyCancelled {
		snap.Cancelled = false
	}
}

func cloneDN11Match(in *model.DN11Match) *model.DN11Match {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneTracerouteHop(h model.TracerouteHop) model.TracerouteHop {
	if h.RTTsMs != nil {
		h.RTTsMs = slices.Clone(h.RTTsMs)
	}
	h.DN11 = cloneDN11Match(h.DN11)
	return h
}

func cloneNodeTaskResult(src *model.NodeTaskResult) *model.NodeTaskResult {
	if src == nil {
		return nil
	}
	cp := *src
	cp.ResolvedDN11 = cloneDN11Match(src.ResolvedDN11)
	if src.Ping != nil {
		p := *src.Ping
		if src.Ping.Packets != nil {
			p.Packets = slices.Clone(src.Ping.Packets)
		}
		cp.Ping = &p
	}
	if src.Tcping != nil {
		tc := *src.Tcping
		if src.Tcping.RTTsMs != nil {
			tc.RTTsMs = slices.Clone(src.Tcping.RTTsMs)
		}
		cp.Tcping = &tc
	}
	if src.HTTP != nil {
		h := *src.HTTP
		if src.HTTP.Timing != nil {
			tm := *src.HTTP.Timing
			h.Timing = &tm
		}
		cp.HTTP = &h
	}
	if src.Traceroute != nil {
		tr := *src.Traceroute
		if src.Traceroute.Hops != nil {
			tr.Hops = make([]model.TracerouteHop, len(src.Traceroute.Hops))
			for i, hop := range src.Traceroute.Hops {
				tr.Hops[i] = cloneTracerouteHop(hop)
			}
		}
		cp.Traceroute = &tr
	}
	if src.DNS != nil {
		d := *src.DNS
		if src.DNS.Records != nil {
			d.Records = slices.Clone(src.DNS.Records)
		}
		cp.DNS = &d
	}
	return &cp
}

func cloneSnapshotLocked(rec *taskRecord) *model.TaskSnapshot {
	src := rec.snapshot
	cp := *src
	if src.Params.Tcping != nil {
		tc := *src.Params.Tcping
		cp.Params.Tcping = &tc
	}
	if src.Params.HTTP != nil {
		h := *src.Params.HTTP
		cp.Params.HTTP = &h
	}
	if src.Params.DNS != nil {
		d := *src.Params.DNS
		cp.Params.DNS = &d
	}
	cp.Results = make(map[uuid.UUID]*model.NodeTaskResult, len(src.Results))
	for k, v := range src.Results {
		cp.Results[k] = cloneNodeTaskResult(v)
	}
	return &cp
}

func (o *Orchestrator) cloneSnapshot(rec *taskRecord) *model.TaskSnapshot {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return cloneSnapshotLocked(rec)
}

// GetTask returns the current snapshot of taskID.
func (o *Orchestrator) GetTask(taskID string) (*model.TaskSnapshot, bool) {
	o.mu.RLock()
	rec, ok := o.tasks[taskID]
	o.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return o.cloneSnapshot(rec), true
}

// SubscribeTask atomically acquires the current enriched snapshot and live enriched event channel for SSE streaming.
func (o *Orchestrator) SubscribeTask(_ context.Context, taskID string) (*model.TaskSnapshot, <-chan *model.TaskEvent, func(), error) {
	o.mu.RLock()
	rec, ok := o.tasks[taskID]
	o.mu.RUnlock()
	if !ok {
		return nil, nil, nil, ErrTaskNotFound
	}

	ch := make(chan *model.TaskEvent, 64)
	rec.mu.Lock()
	snap := cloneSnapshotLocked(rec)
	if rec.done {
		close(ch)
		rec.mu.Unlock()
		return snap, ch, func() {}, nil
	}
	if rec.subscribers == nil {
		rec.subscribers = make(map[chan *model.TaskEvent]struct{})
	}
	rec.subscribers[ch] = struct{}{}
	rec.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			rec.mu.Lock()
			if _, exists := rec.subscribers[ch]; exists {
				delete(rec.subscribers, ch)
				close(ch)
			}
			rec.mu.Unlock()
		})
	}
	return snap, ch, unsub, nil
}

// CancelTask attempts to cancel unfinished subtasks across online nodes.
func (o *Orchestrator) CancelTask(_ context.Context, taskID string) (*model.TaskSnapshot, error) {
	o.mu.RLock()
	rec, ok := o.tasks[taskID]
	o.mu.RUnlock()
	if !ok {
		return nil, ErrTaskNotFound
	}

	rec.mu.Lock()
	var pending []*model.NodeTaskResult
	if !rec.done {
		for _, res := range rec.snapshot.Results {
			if !res.Status.IsTerminal() {
				pending = append(pending, cloneNodeTaskResult(res))
			}
		}
	}
	if rec.done || len(pending) == 0 {
		snap := cloneSnapshotLocked(rec)
		rec.mu.Unlock()
		return snap, nil
	}
	rec.snapshot.Cancelled = true
	rec.mu.Unlock()

	pubCtx, cancelPub := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelPub()

	for _, res := range pending {
		_ = o.hub.CancelTask(res.NodeID, taskID, res.SubtaskID, "cancelled by user")
		_ = o.broker.PublishResult(pubCtx, &model.TaskEvent{
			EventType: "result",
			TaskID:    taskID,
			SubtaskID: res.SubtaskID,
			NodeID:    res.NodeID,
			Type:      res.Type,
			Status:    model.StatusCancelled,
			Result: &model.NodeTaskResult{
				TaskID:         taskID,
				SubtaskID:      res.SubtaskID,
				NodeID:         res.NodeID,
				NodeName:       res.NodeName,
				Region:         res.Region,
				Group:          res.Group,
				NodeASN:        res.NodeASN,
				Type:           res.Type,
				Status:         model.StatusCancelled,
				ErrorMessage:   "用户已手动取消探测",
				FinishedUnixMs: time.Now().UnixMilli(),
			},
		})
	}
	return o.cloneSnapshot(rec), nil
}

// AdminOverview returns internal server state, MQ metrics, and node capacity telemetry.
func (o *Orchestrator) AdminOverview() model.AdminOverview {
	nodes := o.hub.ListNodes()
	var online, offline int
	var totalCap, active uint32
	var totalQueue int
	for _, n := range nodes {
		totalQueue += n.QueueDepth
		if n.Status == "online" {
			online++
			totalCap += n.MaxConcurrency
			active += n.ActiveTasks
		} else {
			offline++
		}
	}
	var accountPub string
	if o.hub != nil && o.hub.AuthManager() != nil {
		accountPub = o.hub.AuthManager().AccountPub()
	}
	return model.AdminOverview{
		Version:                Version,
		DBDriver:               o.cfg.DB.Driver,
		NATSURL:                o.cfg.NATS.URL,
		PublicNATSURL:          o.cfg.NATS.PublicURL,
		NATSAccountPub:         accountPub,
		MaxQueuePerNode:        o.cfg.NATS.MaxQueuePerNode,
		AgentDownloadBaseURL:   o.cfg.AgentDownloadBaseURL,
		HostedBinaries:         ListHostedBinaries(o.cfg.AgentBinDir),
		OnlineNodes:            online,
		OfflineNodes:           offline,
		TotalNodes:             len(nodes),
		TotalCapacity:          totalCap,
		ActiveTasks:            active,
		TotalQueueDepth:        totalQueue,
		TasksCreatedTotal:      o.tasksCreatedTotal.Load(),
		SubtasksEnqueuedTotal:  o.subtasksEnqueuedTotal.Load(),
		SubtasksOverloadTotal:  o.subtasksOverloadTotal.Load(),
		SubtasksExpiredTotal:   o.subtasksExpiredTotal.Load(),
		SubtasksCompletedTotal: o.subtasksCompletedTotal.Load(),
	}
}

// MetricsText renders Prometheus exposition format metrics.
func (o *Orchestrator) MetricsText() string {
	nodes := o.hub.ListNodes()
	online := 0
	var b strings.Builder
	b.WriteString("# HELP dog_nodes_online Number of currently connected probe agents.\n")
	b.WriteString("# TYPE dog_nodes_online gauge\n")
	for _, n := range nodes {
		if n.Status == "online" {
			online++
		}
	}
	fmt.Fprintf(&b, "dog_nodes_online %d\n", online)
	b.WriteString("# HELP dog_nodes_total Total known probe agents.\n")
	b.WriteString("# TYPE dog_nodes_total gauge\n")
	fmt.Fprintf(&b, "dog_nodes_total %d\n", len(nodes))
	b.WriteString("# HELP dog_tasks_created_total Total tasks created.\n")
	b.WriteString("# TYPE dog_tasks_created_total counter\n")
	fmt.Fprintf(&b, "dog_tasks_created_total %d\n", o.tasksCreatedTotal.Load())
	b.WriteString("# HELP dog_subtasks_enqueued_total Total node subtasks enqueued.\n")
	b.WriteString("# TYPE dog_subtasks_enqueued_total counter\n")
	fmt.Fprintf(&b, "dog_subtasks_enqueued_total %d\n", o.subtasksEnqueuedTotal.Load())
	b.WriteString("# HELP dog_subtasks_overloaded_total Total subtasks rejected due to edge overload protection.\n")
	b.WriteString("# TYPE dog_subtasks_overloaded_total counter\n")
	fmt.Fprintf(&b, "dog_subtasks_overloaded_total %d\n", o.subtasksOverloadTotal.Load())
	b.WriteString("# HELP dog_subtasks_expired_total Total subtasks expired in buffer.\n")
	b.WriteString("# TYPE dog_subtasks_expired_total counter\n")
	fmt.Fprintf(&b, "dog_subtasks_expired_total %d\n", o.subtasksExpiredTotal.Load())
	b.WriteString("# HELP dog_subtasks_completed_total Total subtasks completed by agents.\n")
	b.WriteString("# TYPE dog_subtasks_completed_total counter\n")
	fmt.Fprintf(&b, "dog_subtasks_completed_total %d\n", o.subtasksCompletedTotal.Load())
	b.WriteString("# HELP dog_node_queue_depth Current buffered queue depth per node.\n")
	b.WriteString("# TYPE dog_node_queue_depth gauge\n")
	for _, n := range nodes {
		fmt.Fprintf(&b, "dog_node_queue_depth{node_id=%q,region=%q} %d\n", n.ID, n.Region, n.QueueDepth)
	}
	return b.String()
}
