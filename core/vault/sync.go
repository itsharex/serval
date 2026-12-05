package vault

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TombstoneTTL 是删除墓碑的保留时间。超过这个时间的墓碑在保存时清理掉；
// 离线超过这么久的设备再同步时，它在离线前就有、而这边已经删除的记录不会被带回来（见 PrunedBefore）。
var TombstoneTTL = 90 * 24 * time.Hour

// hlc 是混合逻辑时钟：物理时间（毫秒）加一个计数器。
//
// 只用物理时间时，时钟快的设备总是赢；混合逻辑时钟保证因果顺序：一台设备看过（合并过）
// 某个版本之后再做的修改，版本号一定比它大，不管两台设备的时钟差多少。
// 两台设备各自独立修改同一条记录时，仍按物理时间先后取舍，时钟偏差只影响这种真正并发的情况。
type hlc struct {
	ms    int64
	count int
}

// maxCount 是计数器的上限（4 位十进制）。同一毫秒内修改超过这么多次时借用下一毫秒。
const maxCount = 9999

// tick 返回下一个时钟值并推进时钟。
func (c *hlc) tick(now int64) hlc {
	if now > c.ms {
		c.ms, c.count = now, 0
	} else {
		c.count++
		if c.count > maxCount {
			c.ms, c.count = c.ms+1, 0
		}
	}
	return *c
}

// observe 把时钟推进到不小于 rev。
func (c *hlc) observe(rev string) {
	other, ok := parseRev(rev)
	if !ok {
		return
	}
	if other.ms > c.ms || (other.ms == c.ms && other.count > c.count) {
		*c = other
	}
}

// format 生成版本号：16 位毫秒、4 位计数器、设备 ID。定宽，所以字符串比较就是先后顺序；
// 同一时刻两台设备的版本号靠设备 ID 分出先后，合并结果在所有设备上一致。
func (c hlc) format(device string) string {
	return fmt.Sprintf("%016d-%04d-%s", c.ms, c.count, device)
}

func parseRev(rev string) (hlc, bool) {
	parts := strings.SplitN(rev, "-", 3)
	if len(parts) < 2 {
		return hlc{}, false
	}
	ms, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return hlc{}, false
	}
	count := 0
	if len(parts) == 3 {
		if n, err := strconv.Atoi(parts[1]); err == nil {
			count = n
		}
	}
	return hlc{ms: ms, count: count}, true
}

// JSONChange 把一个结构体写成记录，同时记下这个结构体认识哪些字段。
// 写入时只替换这些字段，记录里其他字段原样保留：更新版本的客户端（比如手机）加的字段，
// 不会因为旧版本的桌面端编辑了一下就丢掉。
func JSONChange(kind, id string, value any) (Change, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return Change{}, err
	}
	return Change{Kind: kind, ID: id, Data: data, Known: jsonFields(reflect.TypeOf(value))}, nil
}

var jsonFieldsCache sync.Map // map[reflect.Type][]string

// jsonFields 返回结构体序列化后的全部字段名（包括 omitempty 时可能不出现的字段）。
func jsonFields(t reflect.Type) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return []string{}
	}
	if cached, ok := jsonFieldsCache.Load(t); ok {
		return cached.([]string)
	}
	names := collectJSONFields(t)
	actual, _ := jsonFieldsCache.LoadOrStore(t, names)
	return actual.([]string)
}

func collectJSONFields(t reflect.Type) []string {
	var names []string
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				names = append(names, collectJSONFields(ft)...)
				continue
			}
		}
		if name == "" {
			name = f.Name
		}
		names = append(names, name)
	}
	return names
}

// mergeFields 把 next 合并到 old 上：known 里的字段以 next 为准（next 里没有就删掉，
// 对应 omitempty 清空的情况），其余字段保留 old 的值。
func mergeFields(old, next []byte, known []string) ([]byte, error) {
	var base map[string]json.RawMessage
	if err := json.Unmarshal(old, &base); err != nil || base == nil {
		return next, nil // 原记录不是对象，没有可保留的字段
	}
	var update map[string]json.RawMessage
	if err := json.Unmarshal(next, &update); err != nil {
		return nil, fmt.Errorf("记录内容不是 JSON 对象: %w", err)
	}
	for _, k := range known {
		delete(base, k)
	}
	for k, v := range update {
		base[k] = v
	}
	return json.Marshal(base)
}

// planPrune 计算要保留的顺序、被清理的过期墓碑 ID 与新的清理水位，但不修改内存状态。调用方持有锁。
func (v *Vault) planPrune(now time.Time) (keptOrder []string, prunedIDs []string, nextPrunedBefore int64) {
	cutoff := now.Add(-TombstoneTTL).UnixMilli()
	nextPrunedBefore = v.f.PrunedBefore
	keptOrder = make([]string, 0, len(v.order))
	for _, id := range v.order {
		r := v.records[id]
		if r == nil {
			continue
		}
		if c, ok := parseRev(r.Rev); r.Deleted && ok && c.ms < cutoff {
			prunedIDs = append(prunedIDs, id)
			nextPrunedBefore = max(nextPrunedBefore, c.ms+1)
			continue
		}
		keptOrder = append(keptOrder, id)
	}
	return keptOrder, prunedIDs, nextPrunedBefore
}

// ErrDifferentVault 表示要合并的文件属于另一个保险库。
var ErrDifferentVault = errors.New("这是另一个保险库的文件，不能合并")

// ErrNotEmpty 表示本地已有记录或已经设了主密码，不能整份换成另一份保险库。
var ErrNotEmpty = errors.New("这台设备已有数据，不能整份替换")

// Empty 报告这是不是一份还没有任何记录的未加密保险库。
// 新建设备的空文件有自己的 VaultID，不能和已有保险库 Merge，只能 Adopt。
func (v *Vault) Empty() bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return !v.f.Protected && len(v.records) == 0 && len(v.f.Records) == 0
}

// Adopt 用远端的保险库文件换掉本地的空保险库，并原样写回磁盘。
// 本地已有数据、远端损坏或格式更新时不改本地。换上有主密码的文件后处于锁定状态。
func (v *Vault) Adopt(remote []byte) error {
	var rf file
	if err := json.Unmarshal(remote, &rf); err != nil || rf.VaultID == "" || rf.Format < 1 {
		return errors.New("远端的保险库文件已损坏")
	}
	if rf.Format > formatVersion {
		return fmt.Errorf("另一台设备的 Serval 版本较新（格式 %d），请先升级", rf.Format)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.f.Protected || len(v.records) > 0 || len(v.f.Records) > 0 {
		return ErrNotEmpty
	}
	previous := v.f
	prevClock := v.clock
	v.f = rf
	v.key = nil
	v.records = map[string]*Record{}
	v.order = nil
	v.sealed = map[string]string{}
	v.clock = hlc{}
	v.clock.observe(rf.KeyRev)
	for _, r := range rf.Records {
		v.clock.observe(r.Rev)
	}
	if !rf.Protected {
		for _, r := range rf.Records {
			v.add(&Record{ID: r.ID, Kind: r.Kind, Rev: r.Rev, Deleted: r.Deleted, Data: []byte(r.Data)})
		}
	}
	if err := writeAtomic(v.path, remote); err != nil {
		v.f, v.clock = previous, prevClock
		v.key = nil
		v.records = map[string]*Record{}
		v.order = nil
		v.sealed = map[string]string{}
		return err
	}
	return nil
}

// Merge 把另一台设备的保险库文件合并进来并保存，这是同步的核心。
//
// 规则：按记录 ID 对齐，各取版本号较大的一方；删除以墓碑表示，同样参与比较；
// 本地没有、版本又早于清理水位的记录视为早已删除，不再加回来；
// 同样地，远端没有、本地未删除且早于远端清理水位的记录也视为已在远端删除并清理，避免双端永久分叉。
// 主密码的设置按 KeyRev 取较新的一方。
// 合并只改变本地；把结果传回远端由同步方式负责（上传合并后的文件）。
// 返回本地是否发生了变化。
func (v *Vault) Merge(remote []byte) (bool, error) {
	var rf file
	if err := json.Unmarshal(remote, &rf); err != nil || rf.Format < 1 || rf.VaultID == "" {
		return false, fmt.Errorf("远端的保险库文件已损坏")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case rf.Format > formatVersion:
		return false, fmt.Errorf("另一台设备的 Serval 版本较新（格式 %d），请先升级", rf.Format)
	case rf.VaultID != v.f.VaultID:
		return false, ErrDifferentVault
	case v.state() == Locked:
		return false, ErrLocked
	case rf.Protected && !v.f.Protected:
		return false, errors.New("另一台设备已经设置了主密码，请先在这台设备上用同一个主密码解锁")
	}

	keyChanged := rf.Protected && rf.KeyRev > v.f.KeyRev
	if keyChanged && (rf.KDF == nil || rf.WrappedKey == "") {
		return false, errors.New("远端的保险库主密码头信息已损坏")
	}

	// 先在局部时钟上观察远端版本，只有解密和写盘全部成功后才提交到 v.clock。
	nextClock := v.clock
	watermark := max(v.f.PrunedBefore, rf.PrunedBefore)
	remoteIDs := make(map[string]struct{}, len(rf.Records))
	remoteSealed := make(map[string]string, len(rf.Records))
	var updates []*Record
	for _, r := range rf.Records {
		remoteIDs[r.ID] = struct{}{}
		nextClock.observe(r.Rev)
		local, exists := v.records[r.ID]
		if exists && local.Rev >= r.Rev {
			continue
		}
		if c, ok := parseRev(r.Rev); !exists && !r.Deleted && ok && c.ms < v.f.PrunedBefore {
			continue // 本端已清理过该 ID 的墓碑，说明它早就删除了
		}
		rec := &Record{ID: r.ID, Kind: r.Kind, Rev: r.Rev, Deleted: r.Deleted}
		if !r.Deleted {
			if rf.Protected {
				plain, err := open(v.key, r.Data, recordAAD(r.ID, r.Kind))
				if err != nil {
					return false, errors.New("无法解密另一台设备的数据：两边不是同一把保险库密钥")
				}
				rec.Data = plain
				remoteSealed[r.ID] = r.Data
			} else {
				rec.Data = []byte(r.Data)
			}
		}
		updates = append(updates, rec)
	}
	nextClock.observe(rf.KeyRev)

	// 远端已清理墓碑且推进了 rf.PrunedBefore 时，本地早于 rf.PrunedBefore 且不在远端里的未删除记录应一并清理。
	var orphanIDs []string
	if rf.PrunedBefore > 0 {
		for _, id := range v.order {
			if _, ok := remoteIDs[id]; ok {
				continue
			}
			local := v.records[id]
			if local == nil || local.Deleted {
				continue
			}
			if c, ok := parseRev(local.Rev); ok && c.ms < rf.PrunedBefore {
				orphanIDs = append(orphanIDs, id)
			}
		}
	}

	if len(updates) == 0 && len(orphanIDs) == 0 && !keyChanged && watermark == v.f.PrunedBefore {
		v.clock = nextClock
		return false, nil
	}

	previousFile, previousRecords, previousOrder, previousSealed, previousClock := v.f, cloneRecords(v.records), slices.Clone(v.order), cloneSealed(v.sealed), v.clock
	for _, rec := range updates {
		v.add(rec)
		if rec.Deleted {
			delete(v.sealed, rec.ID)
		} else if enc, ok := remoteSealed[rec.ID]; ok {
			v.sealed[rec.ID] = enc
		} else {
			delete(v.sealed, rec.ID)
		}
	}
	if len(orphanIDs) > 0 {
		orphanSet := make(map[string]struct{}, len(orphanIDs))
		for _, id := range orphanIDs {
			orphanSet[id] = struct{}{}
			delete(v.records, id)
			delete(v.sealed, id)
		}
		kept := make([]string, 0, len(v.order))
		for _, id := range v.order {
			if _, drop := orphanSet[id]; !drop {
				kept = append(kept, id)
			}
		}
		v.order = kept
	}
	if keyChanged {
		v.f.KDF, v.f.WrappedKey, v.f.KeyRev = rf.KDF, rf.WrappedKey, rf.KeyRev
		if rf.KeyCheck != "" {
			v.f.KeyCheck = rf.KeyCheck
		}
	}
	v.f.PrunedBefore = watermark
	v.clock = nextClock
	if err := v.save(); err != nil {
		v.f, v.records, v.order, v.sealed, v.clock = previousFile, previousRecords, previousOrder, previousSealed, previousClock
		return false, err
	}
	return true, nil
}

func cloneRecords(m map[string]*Record) map[string]*Record {
	out := make(map[string]*Record, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneSealed(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Bytes 返回当前保险库文件的内容，供同步方式上传。
func (v *Vault) Bytes() ([]byte, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.state() == Locked {
		return nil, ErrLocked
	}
	return json.MarshalIndent(v.f, "", "  ")
}
