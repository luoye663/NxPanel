package accessanalysis

import (
	"sort"
	"strings"
	"time"
)

type dateKey struct {
	date  string
	value string
}

type anomalyKey struct {
	date   string
	kind   string
	target string
}

type Aggregator struct {
	from         time.Time
	to           time.Time
	limits       AggregationLimits
	distinct     int
	hourly       map[string]*hourBucket
	paths        map[dateKey]*pathBucket
	ips          map[dateKey]*ipBucket
	anomalies    map[anomalyKey]*Anomaly
	entries      []Entry
	truncation   TruncationStats
	hasCachedHr  bool
	lastHourUnix int64
	lastDateStr  string
	lastHourStr  string
}

type hourBucket struct {
	HourlyPoint
	ips map[string]struct{}
}

type pathBucket struct {
	PathStat
	ips map[string]struct{}
}

type ipBucket struct {
	IPStat
	paths map[string]struct{}
}

func NewAggregator(from, to time.Time) *Aggregator {
	return NewAggregatorWithLimits(from, to, DefaultAggregationLimits())
}

func NewAggregatorWithLimits(from, to time.Time, limits AggregationLimits) *Aggregator {
	defaults := DefaultAggregationLimits()
	if limits.Paths <= 0 {
		limits.Paths = defaults.Paths
	}
	if limits.IPs <= 0 {
		limits.IPs = defaults.IPs
	}
	if limits.Hourly <= 0 {
		limits.Hourly = defaults.Hourly
	}
	if limits.Anomalies <= 0 {
		limits.Anomalies = defaults.Anomalies
	}
	if limits.Entries < 0 {
		limits.Entries = 0
	}
	if limits.TotalDistinct <= 0 {
		limits.TotalDistinct = defaults.TotalDistinct
	}
	return &Aggregator{
		from: from, to: to, limits: limits,
		hourly: make(map[string]*hourBucket), paths: make(map[dateKey]*pathBucket),
		ips: make(map[dateKey]*ipBucket), anomalies: make(map[anomalyKey]*Anomaly),
		entries: make([]Entry, 0, min(limits.Entries, 1024)),
	}
}

// To 返回当前聚合窗口的右开区间边界，用于防止扫描游标越过尚未计入统计的新日志。
func (a *Aggregator) To() time.Time {
	return a.to
}

func (a *Aggregator) Add(entry Entry) bool {
	ts, err := time.Parse(time.RFC3339, entry.TS)
	if err != nil {
		return false
	}
	return a.AddParsed(entry, ts)
}

// AddParsed 接收已解析的时间戳，跳过扫描热路径中的二次 time.Parse。
func (a *Aggregator) AddParsed(entry Entry, ts time.Time) bool {
	if ts.IsZero() || ts.Before(a.from) || !ts.Before(a.to) {
		return false
	}
	entry = NormalizeEntryStrings(entry)
	date, hour := a.formatDateHour(ts)

	if hb := a.hourBucket(hour); hb != nil {
		hb.Requests++
		hb.Bytes += entry.Bytes
		a.addUnique(hb.ips, entry.IP)
		if entry.Status >= 400 && entry.Status < 500 {
			hb.Status4xx++
		}
		if entry.Status >= 500 {
			hb.Status5xx++
		}
	}
	if pb := a.pathBucket(date, entry.Path, entry.TS); pb != nil {
		pb.Requests++
		pb.Bytes += entry.Bytes
		a.addUnique(pb.ips, entry.IP)
		pb.LastSeenAt = maxTimeString(pb.LastSeenAt, entry.TS)
		addStatus(&pb.PathStat, entry.Status)
	}
	if ib := a.ipBucket(date, entry.IP, entry.TS); ib != nil {
		ib.Requests++
		ib.Bytes += entry.Bytes
		a.addUnique(ib.paths, entry.Path)
		if entry.Status >= 400 {
			ib.ErrorRequests++
		}
		if ib.SampleUserAgent == "" {
			ib.SampleUserAgent = entry.UserAgent
		}
		ib.FirstSeenAt = minTimeString(ib.FirstSeenAt, entry.TS)
		ib.LastSeenAt = maxTimeString(ib.LastSeenAt, entry.TS)
	}
	if a.limits.Entries > 0 {
		if len(a.entries) < a.limits.Entries {
			a.entries = append(a.entries, entry)
		} else {
			a.truncation.EntriesDropped++
		}
	}
	a.collectAnomaly(date, entry)
	return true
}

func (a *Aggregator) formatDateHour(ts time.Time) (string, string) {
	u := ts.UTC()
	hourUnix := u.Unix() - int64(u.Minute()*60+u.Second())
	if a.hasCachedHr && a.lastHourUnix == hourUnix {
		return a.lastDateStr, a.lastHourStr
	}
	hourStr := u.Format("2006-01-02T15:00:00Z")
	dateStr := hourStr[:10]
	a.hasCachedHr = true
	a.lastHourUnix = hourUnix
	a.lastDateStr = dateStr
	a.lastHourStr = hourStr
	return dateStr, hourStr
}

func (a *Aggregator) Result() AgentScanResponse {
	hourly := make([]HourlyPoint, 0, len(a.hourly))
	for _, bucket := range a.hourly {
		bucket.UniqueIPs = int64(len(bucket.ips))
		hourly = append(hourly, bucket.HourlyPoint)
	}
	sort.Slice(hourly, func(i, j int) bool { return hourly[i].Hour < hourly[j].Hour })
	paths := make([]PathStat, 0, len(a.paths))
	for _, bucket := range a.paths {
		bucket.UniqueIPs = int64(len(bucket.ips))
		paths = append(paths, bucket.PathStat)
	}
	sort.Slice(paths, func(i, j int) bool {
		if paths[i].Requests == paths[j].Requests {
			if paths[i].Date == paths[j].Date {
				return paths[i].Path < paths[j].Path
			}
			return paths[i].Date < paths[j].Date
		}
		return paths[i].Requests > paths[j].Requests
	})
	ips := make([]IPStat, 0, len(a.ips))
	dailyUniqueIPs := make(map[string]int64)
	for _, bucket := range a.ips {
		bucket.UniquePaths = int64(len(bucket.paths))
		ips = append(ips, bucket.IPStat)
		dailyUniqueIPs[bucket.Date]++
	}
	if len(dailyUniqueIPs) == 0 {
		dailyUniqueIPs = nil
	}
	sort.Slice(ips, func(i, j int) bool {
		if ips[i].Requests == ips[j].Requests {
			if ips[i].Date == ips[j].Date {
				return ips[i].IP < ips[j].IP
			}
			return ips[i].Date < ips[j].Date
		}
		return ips[i].Requests > ips[j].Requests
	})
	anomalies := make([]Anomaly, 0, len(a.anomalies))
	for _, item := range a.anomalies {
		anomalies = append(anomalies, *item)
	}
	sort.Slice(anomalies, func(i, j int) bool {
		if anomalies[i].Requests == anomalies[j].Requests {
			if anomalies[i].Date == anomalies[j].Date {
				if anomalies[i].Kind == anomalies[j].Kind {
					return anomalies[i].Target < anomalies[j].Target
				}
				return anomalies[i].Kind < anomalies[j].Kind
			}
			return anomalies[i].Date < anomalies[j].Date
		}
		return anomalies[i].Requests > anomalies[j].Requests
	})
	a.truncation.Truncated = a.truncation.PathsDropped+a.truncation.IPsDropped+a.truncation.HourlyDropped+a.truncation.AnomaliesDropped+a.truncation.EntriesDropped+a.truncation.UniqueValuesDropped > 0
	return AgentScanResponse{DailyUniqueIPs: dailyUniqueIPs, Hourly: hourly, Paths: paths, IPs: ips, EntriesSample: a.entries, Anomalies: anomalies, Truncation: a.truncation}
}

func (a *Aggregator) admitDistinct() bool {
	if a.distinct >= a.limits.TotalDistinct {
		return false
	}
	a.distinct++
	return true
}

func (a *Aggregator) addUnique(values map[string]struct{}, value string) {
	if _, ok := values[value]; ok {
		return
	}
	if !a.admitDistinct() {
		a.truncation.UniqueValuesDropped++
		return
	}
	values[value] = struct{}{}
}

func (a *Aggregator) hourBucket(hour string) *hourBucket {
	if bucket := a.hourly[hour]; bucket != nil {
		return bucket
	}
	if len(a.hourly) >= a.limits.Hourly || !a.admitDistinct() {
		a.truncation.HourlyDropped++
		return nil
	}
	bucket := &hourBucket{HourlyPoint: HourlyPoint{Hour: hour}, ips: make(map[string]struct{})}
	a.hourly[hour] = bucket
	return bucket
}

func (a *Aggregator) pathBucket(date, path, ts string) *pathBucket {
	key := dateKey{date: date, value: path}
	if bucket := a.paths[key]; bucket != nil {
		return bucket
	}
	if len(a.paths) >= a.limits.Paths || !a.admitDistinct() {
		a.truncation.PathsDropped++
		return nil
	}
	bucket := &pathBucket{PathStat: PathStat{Date: date, Path: path, LastSeenAt: ts}, ips: make(map[string]struct{})}
	a.paths[key] = bucket
	return bucket
}

func (a *Aggregator) ipBucket(date, ip, ts string) *ipBucket {
	key := dateKey{date: date, value: ip}
	if bucket := a.ips[key]; bucket != nil {
		return bucket
	}
	if len(a.ips) >= a.limits.IPs || !a.admitDistinct() {
		a.truncation.IPsDropped++
		return nil
	}
	bucket := &ipBucket{IPStat: IPStat{Date: date, IP: ip, FirstSeenAt: ts, LastSeenAt: ts}, paths: make(map[string]struct{})}
	a.ips[key] = bucket
	return bucket
}

func (a *Aggregator) collectAnomaly(date string, entry Entry) {
	kind, target, reason, severity := "", "", "", "medium"
	if entry.IsAnomaly {
		kind, target, reason = "entry", entry.Path, entry.AnomalyReason
		if strings.Contains(reason, "5xx") {
			severity = "high"
		}
	} else if entry.Status == 404 {
		kind, target, reason = "high_404_path", entry.Path, "404 高频路径"
	} else if entry.Status >= 500 {
		kind, target, reason, severity = "5xx_path", entry.Path, "5xx 路径", "high"
	}
	if kind == "" {
		return
	}
	key := anomalyKey{date: date, kind: kind, target: target}
	item := a.anomalies[key]
	if item == nil {
		if len(a.anomalies) >= a.limits.Anomalies || !a.admitDistinct() {
			a.truncation.AnomaliesDropped++
			return
		}
		item = &Anomaly{Date: date, Kind: kind, Target: target, Severity: severity, Reason: reason, FirstSeenAt: entry.TS, LastSeenAt: entry.TS}
		a.anomalies[key] = item
	}
	item.Requests++
	item.FirstSeenAt = minTimeString(item.FirstSeenAt, entry.TS)
	item.LastSeenAt = maxTimeString(item.LastSeenAt, entry.TS)
}

func addStatus(stat *PathStat, status int) {
	switch {
	case status >= 200 && status < 300:
		stat.Status2xx++
	case status >= 300 && status < 400:
		stat.Status3xx++
	case status >= 400 && status < 500:
		stat.Status4xx++
	case status >= 500:
		stat.Status5xx++
	}
}

func minTimeString(a, b string) string {
	if a == "" || b < a {
		return b
	}
	return a
}
func maxTimeString(a, b string) string {
	if b > a {
		return b
	}
	return a
}
