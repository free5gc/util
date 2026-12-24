package serviceuri

import (
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"

	"github.com/free5gc/openapi/models"
)

// ErrServiceNotFound indicates that no REGISTERED NFService with the requested
// service name exists.
var ErrServiceNotFound = errors.New("NFService not found")

// Random sources for NF selection; replaced in tests.
var (
	randInt63n = rand.Int63n
	shuffle    = rand.Shuffle
)

type candidate struct {
	profile  *models.Nrf_NFDisc_NFProfile
	service  models.Nrf_NFDisc_NFService
	priority int32
	capacity int32
}

// ResolveNFServiceURI returns the API root of service name in one NF profile.
func ResolveNFServiceURI(
	profile *models.Nrf_NFDisc_NFProfile,
	name models.Nrf_NFMgmt_ServiceName,
	opts Options,
) (string, error) {
	if profile == nil {
		return "", errors.New("NF profile is nil")
	}
	_, uri, err := resolve(matchingCandidates(profile, name), name, opts)
	return uri, err
}

// ResolveFromSearchResult selects an NF instance from an NRF discovery result
// and returns it with the API root of service name.
func ResolveFromSearchResult(
	instances []models.Nrf_NFDisc_NFProfile,
	name models.Nrf_NFMgmt_ServiceName,
	opts Options,
) (*models.Nrf_NFDisc_NFProfile, string, error) {
	var cands []candidate
	for i := range instances {
		cands = append(cands, matchingCandidates(&instances[i], name)...)
	}
	return resolve(cands, name, opts)
}

// resolve tries the candidates in selection order and returns the first one
// that yields a valid API root.
func resolve(
	cands []candidate, name models.Nrf_NFMgmt_ServiceName, opts Options,
) (*models.Nrf_NFDisc_NFProfile, string, error) {
	if len(cands) == 0 {
		return nil, "", fmt.Errorf("%w: %q", ErrServiceNotFound, name)
	}
	var errs skippedErrors
	for _, c := range orderCandidates(cands) {
		uri, err := resolveService(toProfile(c.profile), toService(c.service), opts)
		if err == nil {
			return c.profile, uri, nil
		}
		errs = append(errs, fmt.Errorf("NFService %q of NF %s: %w", name, c.profile.NfInstanceId, err))
	}
	return nil, "", errs
}

// skippedErrors reports why each candidate was skipped when none is usable,
// on one line so that it fits a single log entry.
type skippedErrors []error

func (e skippedErrors) Error() string {
	msgs := make([]string, len(e))
	for i, err := range e {
		msgs[i] = err.Error()
	}
	return strings.Join(msgs, "; ")
}

func (e skippedErrors) Unwrap() []error { return e }

// matchingCandidates returns the REGISTERED NFServices named name.
//
// TS 29.510 6.1.6.2.2: the NRF returns either nfServiceList or the deprecated
// nfServices (NOTE 15), and NFService priority / capacity have precedence over
// the NFProfile values. The models cannot tell an absent value from 0, so 0
// falls back to the NFProfile value.
func matchingCandidates(profile *models.Nrf_NFDisc_NFProfile, name models.Nrf_NFMgmt_ServiceName) []candidate {
	services := profile.NfServices
	if len(profile.NfServiceList) != 0 {
		services = make([]models.Nrf_NFDisc_NFService, 0, len(profile.NfServiceList))
		for _, s := range profile.NfServiceList {
			services = append(services, s)
		}
	}

	var out []candidate
	for _, s := range services {
		if s.ServiceName != name || s.NfServiceStatus != models.Nrf_NFMgmt_NFServiceStatus_REGISTERED {
			continue
		}
		c := candidate{profile: profile, service: s, priority: s.Priority, capacity: s.Capacity}
		if c.priority == 0 {
			c.priority = profile.Priority
		}
		if c.capacity == 0 {
			c.capacity = profile.Capacity
		}
		out = append(out, c)
	}
	return out
}

// orderCandidates applies TS 29.510 6.1.6.2.2 NOTE 4: priority and capacity are
// used like SRV priority and weight in IETF RFC 2782. Lower priority comes
// first; within a priority, the RFC 2782 weighted random order is used.
func orderCandidates(cands []candidate) []candidate {
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].priority < cands[j].priority })

	ordered := make([]candidate, 0, len(cands))
	for start := 0; start < len(cands); {
		end := start
		for end < len(cands) && cands[end].priority == cands[start].priority {
			end++
		}
		ordered = append(ordered, orderByWeight(cands[start:end])...)
		start = end
	}
	return ordered
}

// orderByWeight implements the RFC 2782 weight algorithm: weight 0 entries
// first, pick a uniform random number in [0, sum], select the first entry whose
// running sum is >= that number, and repeat for the remaining entries.
func orderByWeight(group []candidate) []candidate {
	remaining := append([]candidate(nil), group...)
	shuffle(len(remaining), func(i, j int) { remaining[i], remaining[j] = remaining[j], remaining[i] })
	sort.SliceStable(remaining, func(i, j int) bool {
		return remaining[i].capacity == 0 && remaining[j].capacity != 0
	})

	ordered := make([]candidate, 0, len(group))
	for len(remaining) > 0 {
		var sum int64
		for _, c := range remaining {
			sum += int64(c.capacity)
		}
		r := randInt63n(sum + 1)
		pick := len(remaining) - 1
		var running int64
		for i, c := range remaining {
			running += int64(c.capacity)
			if running >= r {
				pick = i
				break
			}
		}
		ordered = append(ordered, remaining[pick])
		remaining = append(remaining[:pick], remaining[pick+1:]...)
	}
	return ordered
}

func toProfile(p *models.Nrf_NFDisc_NFProfile) profileInfo {
	return profileInfo{
		FQDN:          p.Fqdn,
		InterPlmnFQDN: p.InterPlmnFqdn,
		IPv4Addresses: p.Ipv4Addresses,
		IPv6Addresses: p.Ipv6Addresses,
	}
}

func toService(s models.Nrf_NFDisc_NFService) serviceInfo {
	endpoints := make([]endpoint, 0, len(s.IpEndPoints))
	for _, ep := range s.IpEndPoints {
		endpoints = append(endpoints, endpoint{IPv4Address: ep.Ipv4Address, IPv6Address: ep.Ipv6Address, Port: ep.Port})
	}
	return serviceInfo{
		Scheme:        string(s.Scheme),
		FQDN:          s.Fqdn,
		InterPlmnFQDN: s.InterPlmnFqdn,
		APIPrefix:     s.ApiPrefix,
		Endpoints:     endpoints,
	}
}
