package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/anyproto/any-agents/internal/pureengine"
)

const defaultRequestTimeout = 90 * time.Second

// Client is the thin HTTP layer over the local any server. Every method
// maps 1:1 onto one route; shapes follow any's docs/03-api.md.
type Client struct {
	base              string
	hc                *http.Client
	ensuredLocalColls *sync.Map // "scope|spaceId|name" -> struct{}{}
	readOnly          bool
}

func NewClient() *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 32
	tr.MaxIdleConnsPerHost = 16
	return &Client{
		base:              "http://" + resolveAddr(),
		hc:                &http.Client{Timeout: defaultRequestTimeout, Transport: tr},
		ensuredLocalColls: &sync.Map{},
	}
}

type apiError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *apiError) Error() string {
	return fmt.Sprintf("server %d %s: %s", e.Status, e.Code, e.Message)
}

// isCode reports whether err is an any error with the given code.
func isCode(err error, code string) bool {
	ae, ok := err.(*apiError)
	return ok && ae.Code == code
}

// transient reports whether err is the server being away rather than the
// request being wrong: a network failure, an event stream to reopen, a
// gateway status, or 401 auth.required while the app restarts and has not
// unlocked an account.
// Any transport failure counts: *url.Error is a net.Error on every OS (the
// syscall checks below are only belts; a refused dial on Windows is not
// syscall.ECONNREFUSED, see golang/go#45621).
func transient(err error) bool {
	if err == nil {
		return false
	}
	ae, ok := err.(*apiError)
	if !ok {
		var ne net.Error
		var se *streamEndError
		return errors.As(err, &ne) || errors.As(err, &se) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
			errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET)
	}
	return ae.Status == 502 || ae.Status == 503 || ae.Status == 504 ||
		(ae.Status == 401 && ae.Code == "auth.required")
}

func isReadOnlyAllowedRequest(method, path string) bool {
	if method == "GET" {
		return true
	}
	if method != "POST" {
		return false
	}
	switch {
	case path == "/v1/local/get",
		path == "/v1/local/query",
		strings.HasSuffix(path, "/query"),
		strings.HasSuffix(path, "/aggregate"),
		strings.HasSuffix(path, "/search"),
		strings.HasSuffix(path, "/history/diff"):
		return true
	default:
		return false
	}
}

func (c *Client) do(method, path string, in, out any) error {
	if c.readOnly && !isReadOnlyAllowedRequest(method, path) {
		return fmt.Errorf("read-only client blocked %s %s", method, path)
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, rerr := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return decodeError(resp.StatusCode, data)
	}
	if rerr != nil {
		// A body cut short (the server went away mid-response) is a
		// transport error, not a malformed reply.
		return rerr
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func decodeError(status int, data []byte) error {
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &env)
	if env.Error.Code == "" {
		env.Error.Message = strings.TrimSpace(string(data))
	}
	return &apiError{Status: status, Code: env.Error.Code, Message: env.Error.Message, Details: env.Error.Details}
}

func seg(s string) string { return url.PathEscape(s) }

func (c *Client) Health() error { return c.do("GET", "/v1/health", nil, nil) }

// --- account / spaces ---

type Account struct {
	Id          string `json:"id"`
	TechSpaceId string `json:"techSpaceId"`
}

func (c *Client) Account() (*Account, error) {
	var out Account
	return &out, c.do("GET", "/v1/account", nil, &out)
}

// isLocalDisabled reports whether err is 409 local.disabled.
func isLocalDisabled(err error) bool {
	ae, ok := err.(*apiError)
	return ok && (ae.Code == "local.disabled" || (ae.Status == 409 && strings.Contains(ae.Message, "local.disabled")))
}

type SpaceInfo struct {
	Id                 string `json:"id"`
	Name               string `json:"name"`
	Author             string `json:"author,omitempty"`
	SpaceType          string `json:"spaceType"`
	Type               string `json:"type,omitempty"`
	OwnRole            string `json:"ownRole"`
	Status             string `json:"status"`
	SpaceIndexObjectId string `json:"spaceIndexObjectId"`
}

// GetSpace reads one space row (a member's view, any status).
func (c *Client) GetSpace(space string) (*SpaceInfo, error) {
	var out SpaceInfo
	return &out, c.do("GET", "/v1/spaces/"+seg(space), nil, &out)
}

// --- members ---

// Member is one row of a space's roster: identity, role and profile.
type Member struct {
	Identity   string `json:"identity"`
	Permission string `json:"permission"`
	Status     string `json:"status"`
	Name       string `json:"name"`
}

func (c *Client) Members(space string) ([]Member, error) {
	var out struct {
		Members []Member `json:"members"`
	}
	return out.Members, c.do("GET", "/v1/spaces/"+seg(space)+"/members", nil, &out)
}

func (c *Client) MemberMe(space string) (*Member, error) {
	var out Member
	return &out, c.do("GET", "/v1/spaces/"+seg(space)+"/members/me", nil, &out)
}

func (c *Client) ListSpaces() ([]SpaceInfo, error) {
	var out struct {
		Spaces []SpaceInfo `json:"spaces"`
	}
	return out.Spaces, c.do("GET", "/v1/spaces", nil, &out)
}

func (c *Client) CreateSpace(name, description string) (string, error) {
	var out struct {
		Id string `json:"id"`
	}
	return out.Id, c.do("POST", "/v1/spaces", map[string]string{"name": name, "description": description}, &out)
}

func (c *Client) DeleteSpace(space string) error {
	return c.do("DELETE", "/v1/spaces/"+seg(space), nil, nil)
}

// --- bundles ---

type Bundle struct {
	Id      string   `json:"id"`
	Name    string   `json:"name"`
	RootId  string   `json:"rootId"`
	Roots   []string `json:"roots"`
	Losers  []string `json:"losers"`
	Derived bool     `json:"derived"`
}

// BundleEnsure is the adopt-or-install request. xKey + properties (+
// parts, layout) declare a type on the root; Collection declares a
// collection instead (no parts, no layout).
type BundleEnsure struct {
	Id              string           `json:"id"`
	Name            string           `json:"name,omitempty"`
	XKey            string           `json:"xKey,omitempty"`
	Layout          map[string]any   `json:"layout,omitempty"`
	Hidden          bool             `json:"hidden,omitempty"`
	Collection      bool             `json:"collection,omitempty"`
	Derived         bool             `json:"derived,omitempty"`
	RootType        string           `json:"rootType,omitempty"`
	RootCollections []string         `json:"rootCollections,omitempty"`
	RootProperties  map[string]any   `json:"rootProperties,omitempty"`
	Properties      []PropertyDraft  `json:"properties,omitempty"`
	Parts           []map[string]any `json:"parts,omitempty"`
}

func (c *Client) EnsureBundle(space string, req *BundleEnsure) (*Bundle, bool, error) {
	var out struct {
		Bundle    Bundle `json:"bundle"`
		Installed bool   `json:"installed"`
	}
	err := c.do("POST", "/v1/spaces/"+seg(space)+"/bundles", req, &out)
	return &out.Bundle, out.Installed, err
}

func (c *Client) ListBundles(space string) ([]Bundle, bool, error) {
	var out struct {
		Bundles []Bundle `json:"bundles"`
		Synced  bool     `json:"synced"`
	}
	err := c.do("GET", "/v1/spaces/"+seg(space)+"/bundles", nil, &out)
	return out.Bundles, out.Synced, err
}

func (c *Client) GetBundle(space, id string) (*Bundle, error) {
	var out struct {
		Bundle Bundle `json:"bundle"`
	}
	err := c.do("GET", "/v1/spaces/"+seg(space)+"/bundles/"+seg(id), nil, &out)
	return &out.Bundle, err
}

// BundleChild mints (or resolves) the deterministic child of a bundle root.
func (c *Client) BundleChild(space, bundleId, seed, typeId string, collections []string) (string, error) {
	var out struct {
		ObjectId string `json:"objectId"`
	}
	body := map[string]any{"seed": seed, "type": typeId}
	if len(collections) > 0 {
		body["collections"] = collections
	}
	return out.ObjectId, c.do("POST", "/v1/spaces/"+seg(space)+"/bundles/"+seg(bundleId)+"/children", body, &out)
}

// --- catalog ---

type CatalogBundleResult struct {
	Usecase    string            `json:"usecase"`
	Id         string            `json:"id"`
	Bundle     Bundle            `json:"bundle"`
	Installed  bool              `json:"installed"`
	TypeId     string            `json:"typeId"`
	Properties map[string]string `json:"properties"`
}

func (c *Client) CatalogSetup(space, usecase string) ([]CatalogBundleResult, error) {
	var out struct {
		Bundles []CatalogBundleResult `json:"bundles"`
	}
	return out.Bundles, c.do("POST", "/v1/catalog/"+seg(usecase)+"/setup", map[string]string{"spaceId": space}, &out)
}

// --- types, properties, parts ---

type TypeInfo struct {
	Id      string         `json:"id"`
	XKey    string         `json:"xKey"`
	Name    string         `json:"name"`
	Weight  int            `json:"weight"`
	Layout  map[string]any `json:"layout"`
	Hidden  bool           `json:"hidden"`
	BuiltIn bool           `json:"builtIn"`
}

func (c *Client) ListTypes(space string) ([]TypeInfo, error) {
	var out struct {
		Types []TypeInfo `json:"types"`
	}
	return out.Types, c.do("GET", "/v1/spaces/"+seg(space)+"/types?includeHidden=true", nil, &out)
}

type PropertyDraft struct {
	XKey        string         `json:"xKey"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Kind        string         `json:"kind"`
	Meta        map[string]any `json:"meta,omitempty"`
	XFormat     map[string]any `json:"xFormat,omitempty"`
}

type PropertyInfo struct {
	Id      string         `json:"id"`
	XKey    string         `json:"xKey"`
	Name    string         `json:"name"`
	Kind    string         `json:"kind"`
	XFormat map[string]any `json:"xFormat"`
}

func (c *Client) ListProperties(space, typeId string) ([]PropertyInfo, error) {
	var out struct {
		Properties []PropertyInfo `json:"properties"`
	}
	return out.Properties, c.do("GET", "/v1/spaces/"+seg(space)+"/types/"+seg(typeId)+"/properties", nil, &out)
}

type PartDataset struct {
	Id         string `json:"id"`
	Key        string `json:"key"`
	Collection string `json:"collection"`
	Module     string `json:"module"`
	Shared     bool   `json:"shared"`
}

type PartInfo struct {
	Id       string        `json:"id"`
	Key      string        `json:"key"`
	Name     string        `json:"name"`
	Datasets []PartDataset `json:"datasets"`
}

func (c *Client) ListParts(space, typeId string) ([]PartInfo, error) {
	var out struct {
		Parts []PartInfo `json:"parts"`
	}
	return out.Parts, c.do("GET", "/v1/spaces/"+seg(space)+"/types/"+seg(typeId)+"/parts", nil, &out)
}

func (c *Client) PatchType(space, typeId string, patch map[string]any) error {
	return c.do("PATCH", "/v1/spaces/"+seg(space)+"/types/"+seg(typeId), patch, nil)
}

// ListCollectionProperties resolves a collection's columns (xKey → id).
// PatchCollection updates a collection's name, description, hidden or meta.
func (c *Client) PatchCollection(space, collectionId string, patch map[string]any) error {
	return c.do("PATCH", "/v1/spaces/"+seg(space)+"/collections/"+seg(collectionId), patch, nil)
}

func (c *Client) ListCollectionProperties(space, collectionId string) ([]PropertyInfo, error) {
	var out struct {
		Properties []PropertyInfo `json:"properties"`
	}
	return out.Properties, c.do("GET", "/v1/spaces/"+seg(space)+"/collections/"+seg(collectionId)+"/properties", nil, &out)
}

// --- objects ---

// CreateObject mints an object of one type, filed under collections;
// initial is keyed by owner (the type, a collection, or "any").
func (c *Client) CreateObject(space, typeId string, collections []string, initial map[string]any) (string, error) {
	var out struct {
		ObjectId string `json:"objectId"`
	}
	body := map[string]any{"type": typeId}
	if len(collections) > 0 {
		body["collections"] = collections
	}
	if len(initial) > 0 {
		body["initialProperties"] = initial
	}
	return out.ObjectId, c.do("POST", "/v1/spaces/"+seg(space)+"/objects", body, &out)
}

func (c *Client) GetObject(space, objectId string) (map[string]any, error) {
	var out struct {
		Record map[string]any `json:"record"`
	}
	return out.Record, c.do("GET", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId), nil, &out)
}

func (c *Client) DeleteObject(space, objectId string) error {
	return c.do("DELETE", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId), nil, nil)
}

// SetProperties writes values under one owner (type or collection): {propId: value}.
func (c *Client) SetProperties(space, objectId, ownerId string, patch map[string]any) error {
	return c.do("POST", "/v1/spaces/"+seg(space)+"/properties/"+seg(objectId)+"/set/"+seg(ownerId),
		map[string]any{"patch": patch}, nil)
}

// SetPropertiesWithResult writes values under one owner and returns the changeId/versionId.
func (c *Client) SetPropertiesWithResult(space, objectId, ownerId string, patch map[string]any) (*WriteResult, error) {
	var out WriteResult
	err := c.do("POST", "/v1/spaces/"+seg(space)+"/properties/"+seg(objectId)+"/set/"+seg(ownerId),
		map[string]any{"patch": patch}, &out)
	return &out, err
}

// AttachCollection files an object under a collection (idempotent).
func (c *Client) AttachCollection(space, objectId, collectionId string) error {
	return c.do("POST", "/v1/spaces/"+seg(space)+"/properties/"+seg(objectId)+"/collections/"+seg(collectionId), nil, nil)
}

func (c *Client) DetachCollection(space, objectId, collectionId string) error {
	return c.do("DELETE", "/v1/spaces/"+seg(space)+"/properties/"+seg(objectId)+"/collections/"+seg(collectionId), nil, nil)
}

type Query struct {
	ObjectId       string         `json:"objectId,omitempty"`
	Dataset        string         `json:"dataset,omitempty"`
	Filter         map[string]any `json:"filter,omitempty"`
	Sort           []string       `json:"sort,omitempty"`
	Limit          int            `json:"limit,omitempty"`
	Offset         int            `json:"offset,omitempty"`
	IncludeTotal   bool           `json:"includeTotal,omitempty"`
	IncludeDeleted bool           `json:"includeDeleted,omitempty"`
	Projection     map[string]any `json:"projection,omitempty"`
}

type queryResult struct {
	Records    []map[string]any `json:"records"`
	Total      int              `json:"total"`
	HasNext    bool             `json:"hasNext"`
	StoreEpoch string           `json:"storeEpoch,omitempty"`
}

// QueryObjects reads the cross-object collection (one row per object).
func (c *Client) QueryObjects(space string, q Query) ([]map[string]any, error) {
	var out queryResult
	err := c.do("POST", "/v1/spaces/"+seg(space)+"/objects/query", q, &out)
	return out.Records, err
}

// QueryObjectsWithEpoch reads object rows and returns the server's storeEpoch for O(1) change checks (SA5).
func (c *Client) QueryObjectsWithEpoch(space string, q Query) ([]map[string]any, string, bool, error) {
	var out queryResult
	err := c.do("POST", "/v1/spaces/"+seg(space)+"/objects/query", q, &out)
	return out.Records, out.StoreEpoch, out.HasNext, err
}

// QueryObjectsAllWithEpoch pages through every matching object row and returns the latest storeEpoch.
func (c *Client) QueryObjectsAllWithEpoch(space string, q Query) ([]map[string]any, string, error) {
	const page = 1000
	q.Limit, q.Offset = page, 0
	var all []map[string]any
	var epoch string
	for {
		var out queryResult
		if err := c.do("POST", "/v1/spaces/"+seg(space)+"/objects/query", q, &out); err != nil {
			return nil, "", err
		}
		if out.StoreEpoch != "" {
			epoch = out.StoreEpoch
		}
		all = append(all, out.Records...)
		if !out.HasNext && len(out.Records) < page {
			return all, epoch, nil
		}
		if len(out.Records) == 0 {
			return all, epoch, nil
		}
		q.Offset += len(out.Records)
	}
}

// QueryObjectsAll pages through every matching object row.
func (c *Client) QueryObjectsAll(space string, q Query) ([]map[string]any, error) {
	const page = 500
	q.Limit, q.Offset = page, 0
	var all []map[string]any
	for {
		var out queryResult
		if err := c.do("POST", "/v1/spaces/"+seg(space)+"/objects/query", q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Records...)
		if len(out.Records) < page {
			return all, nil
		}
		q.Offset += page
	}
}

// QueryRecords reads one object's dataset.
func (c *Client) QueryRecords(space, objectId, dataset string, filter map[string]any, sort []string, limit int) ([]map[string]any, error) {
	var out queryResult
	q := Query{ObjectId: objectId, Dataset: dataset, Filter: filter, Sort: sort, Limit: limit}
	err := c.do("POST", "/v1/spaces/"+seg(space)+"/query", q, &out)
	return out.Records, err
}

// QueryWhole runs q as one request. Without a limit it returns every
// match, so no page can shift under a write between pages.
func (c *Client) QueryWhole(space string, q Query) ([]map[string]any, error) {
	var out queryResult
	err := c.do("POST", "/v1/spaces/"+seg(space)+"/query", q, &out)
	return out.Records, err
}

func (c *Client) QueryRecordsAll(space, objectId, dataset string, filter map[string]any, sort []string) ([]map[string]any, error) {
	const page = 1000
	q := Query{ObjectId: objectId, Dataset: dataset, Filter: filter, Sort: sort, Limit: page}
	var all []map[string]any
	for {
		var out queryResult
		if err := c.do("POST", "/v1/spaces/"+seg(space)+"/query", q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Records...)
		if len(out.Records) < page {
			return all, nil
		}
		q.Offset += page
	}
}

type UpsertRecord struct {
	Id     string         `json:"id"`
	Fields map[string]any `json:"fields"`
}

type UpsertResult struct {
	Created    int `json:"created"`
	Updated    int `json:"updated"`
	Skipped    int `json:"skipped"`
	Rejections []struct {
		Index  int    `json:"index"`
		Id     string `json:"id"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
	} `json:"rejections"`

	// Upsert fills these in itself, also when it returns an error: the ids
	// the server confirmed, and why every other id that was not rejected is
	// unconfirmed. A caller may only treat a confirmed record as synced.
	Stored      map[string]bool  `json:"-"`
	Unconfirmed map[string]error `json:"-"`
}

// errNotSent marks records that an earlier failure kept from being sent.
var errNotSent = errors.New("not sent")

const (
	upsertMaxDocs  = 25
	upsertMaxBytes = 256 * 1024
)

func isPayloadTooLarge(err error) bool {
	if isCode(err, "request.too_large") {
		return true
	}
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusRequestEntityTooLarge
}

// mayBeStored reports whether the server has the record or could have it.
// Only a missing or failed answer leaves that open.
func (r *UpsertResult) mayBeStored(id string) bool {
	err := r.Unconfirmed[id]
	var ae *apiError
	refused := errors.As(err, &ae) && ae.Status < http.StatusInternalServerError
	return r.Stored[id] || (err != nil && !refused && !errors.Is(err, errNotSent))
}

// problem says why a record is not confirmed.
func (r *UpsertResult) problem(id string) string {
	switch err := r.Unconfirmed[id]; {
	case isPayloadTooLarge(err):
		return "over the server's size limit"
	case errors.Is(err, errNotSent):
		return "not sent, an earlier write failed"
	case r.mayBeStored(id):
		return "no confirmation, the server may have stored it: " + err.Error()
	default:
		return "refused: " + err.Error()
	}
}

// Upsert writes records in batches the server accepts. A record over the
// size limit does not hold back the others. Any other failure stops it.
func (c *Client) Upsert(space, objectId, dataset string, records []UpsertRecord) (*UpsertResult, error) {
	send := func(batch []UpsertRecord) (*UpsertResult, error) {
		var out UpsertResult
		body := map[string]any{"objectId": objectId, "dataset": dataset, "records": batch, "traceIds": []string{"any-agents"}}
		return &out, c.do("POST", "/v1/spaces/"+seg(space)+"/upsert", body, &out)
	}
	if len(records) == 0 {
		return send(records)
	}
	total := UpsertResult{Stored: map[string]bool{}, Unconfirmed: map[string]error{}}
	merge := func(offset int, batch []UpsertRecord, res *UpsertResult) {
		total.Created += res.Created
		total.Updated += res.Updated
		total.Skipped += res.Skipped
		rejected := map[string]bool{}
		for _, rej := range res.Rejections {
			rejected[rej.Id] = true
			rej.Index += offset
			total.Rejections = append(total.Rejections, rej)
		}
		for _, rec := range batch {
			if !rejected[rec.Id] {
				total.Stored[rec.Id] = true
			}
		}
	}
	// stop reports the records of the failed request and all later ones.
	stop := func(from, sent int, err error) (*UpsertResult, error) {
		for i, rec := range records[from:] {
			total.Unconfirmed[rec.Id] = errNotSent
			if i < sent {
				total.Unconfirmed[rec.Id] = err
			}
		}
		return &total, err
	}
	var lastErr error
	off := 0
	for off < len(records) {
		end := off
		chunkBytes := 0
		for end < len(records) && end-off < upsertMaxDocs {
			b, err := json.Marshal(records[end])
			recBytes := len(b)
			if err != nil {
				recBytes = 0
			}
			// Always include at least one record per chunk even if it exceeds upsertMaxBytes.
			if end > off && chunkBytes+recBytes > upsertMaxBytes {
				break
			}
			chunkBytes += recBytes
			end++
		}
		chunkStart := off
		chunk := records[off:end]
		off = end
		res, err := send(chunk)
		if err == nil {
			merge(chunkStart, chunk, res)
			continue
		}
		if !isPayloadTooLarge(err) {
			return stop(chunkStart, len(chunk), err)
		}
		if len(chunk) == 1 {
			lastErr = err
			total.Unconfirmed[chunk[0].Id] = err
			continue
		}
		// Fall back per-record on HTTP 413 so one oversized entry cannot block sibling records.
		for i, rec := range chunk {
			rres, rerr := send([]UpsertRecord{rec})
			if rerr != nil {
				if !isPayloadTooLarge(rerr) {
					return stop(chunkStart+i, 1, rerr)
				}
				lastErr = rerr
				total.Unconfirmed[rec.Id] = rerr
				continue
			}
			merge(chunkStart+i, []UpsertRecord{rec}, rres)
		}
	}
	return &total, lastErr
}

type ModifyOp struct {
	Type  string `json:"type"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

type ModifyRecord struct {
	Id     string     `json:"id"`
	Upsert bool       `json:"upsert,omitempty"`
	Ops    []ModifyOp `json:"ops"`
}

type ModifyResult struct {
	VersionId  string   `json:"versionId,omitempty"`
	ChangeId   string   `json:"changeId,omitempty"`
	RecordIds  []string `json:"recordIds,omitempty"`
	Rejections []struct {
		Id     string `json:"id"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
	} `json:"rejections"`
}

func (c *Client) Modify(space, objectId, dataset string, records []ModifyRecord) (*ModifyResult, error) {
	var out ModifyResult
	body := map[string]any{"objectId": objectId, "dataset": dataset, "records": records}
	return &out, c.do("POST", "/v1/spaces/"+seg(space)+"/modify", body, &out)
}

func (c *Client) DeleteRecords(space, objectId, dataset string, ids []string) error {
	body := map[string]any{"objectId": objectId, "dataset": dataset, "recordIds": ids}
	return c.do("POST", "/v1/spaces/"+seg(space)+"/delete-records", body, nil)
}

func (c *Client) Aggregate(space, objectId, dataset string, pipeline []map[string]any) ([]map[string]any, error) {
	var out struct {
		Records []map[string]any `json:"records"`
	}
	body := map[string]any{"objectId": objectId, "dataset": dataset, "pipeline": pipeline}
	return out.Records, c.do("POST", "/v1/spaces/"+seg(space)+"/aggregate", body, &out)
}

func (c *Client) AggregateObjects(space string, pipeline []map[string]any) ([]map[string]any, error) {
	var out struct {
		Records []map[string]any `json:"records"`
	}
	return out.Records, c.do("POST", "/v1/spaces/"+seg(space)+"/objects/aggregate", map[string]any{"pipeline": pipeline}, &out)
}

// --- search ---

type SearchHit struct {
	companion string  // verified by local ranking for this question only
	bothLegs  bool    // computed locally, never trusted from the wire
	Scope     string  `json:"scope"`
	ObjectId  string  `json:"objectId"`
	Dataset   string  `json:"dataset"`
	RecordId  string  `json:"recordId"`
	Data      string  `json:"data"`
	Score     float64 `json:"score"`
	Match     string  `json:"match,omitempty"`
}

type SearchResult struct {
	Hits         []SearchHit `json:"hits"`
	Mode         string      `json:"mode"`
	VectorStatus string      `json:"vectorStatus"`
	// A filtered search ran out of index reads before filling its page.
	Truncated bool `json:"truncated,omitempty"`
	// ScoreScale is "unit" when hybrid content scores read 0–1; absent
	// from a server that returns the raw RRF sum.
	ScoreScale string `json:"scoreScale"`
}

const scoreScaleUnit = "unit"

// searchModeHybrid is the mode of a reply that fused both legs.
const searchModeHybrid = "hybrid"

// Search runs the space's hybrid search. Objects in any-ui's bin are
// left out, as every listing leaves them out.
func (c *Client) Search(space, query string, limit int) (*SearchResult, error) {
	return c.SearchFiltered(space, query, limit, nil)
}

// SearchFiltered runs hybrid search with an optional extra filter AND-ed with bin exclusion.
func (c *Client) SearchFiltered(space, query string, limit int, extraFilter map[string]any) (*SearchResult, error) {
	return c.SearchMode(space, query, searchModeHybrid, limit, extraFilter)
}

// searchModeVector is the mode of a reply that ran the vector leg alone. Its scores are
// raw cosine similarities, the only absolute relevance figure the server returns: a
// hybrid reply's unit score is the reciprocal-rank sum divided by its maximum, so the
// first hit reads 1.0 whether or not anything in the space is about the query.
const searchModeVector = "vector"

// searchModeFTS runs the full-text leg alone without re-embedding the query.
const searchModeFTS = "fts"

// SearchMode runs one search mode with an optional extra filter AND-ed with bin exclusion.
func (c *Client) SearchMode(space, query, mode string, limit int, extraFilter map[string]any) (*SearchResult, error) {
	var out SearchResult
	filter := map[string]any{"any.collections": map[string]any{"$nin": []string{"bin"}}}
	if extraFilter != nil {
		filter = map[string]any{"$and": []any{filter, extraFilter}}
	}
	body := map[string]any{"query": query, "mode": mode, "limit": limit, "maxData": 700, "filter": filter}
	return &out, c.do("POST", "/v1/spaces/"+seg(space)+"/search", body, &out)
}

// --- backlinks ---

type LinkEdge struct {
	Source struct {
		ObjectId string `json:"objectId"`
		Dataset  string `json:"dataset"`
		RecordId string `json:"recordId"`
		TypeId   string `json:"typeId"`
	} `json:"source"`
	Kind string `json:"kind"`
}

func (c *Client) Backlinks(space, objectId string) ([]LinkEdge, error) {
	var out struct {
		Object []LinkEdge `json:"object"`
		Parts  []LinkEdge `json:"parts"`
	}
	err := c.do("GET", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId)+"/backlinks?limit=500", nil, &out)
	return append(out.Object, out.Parts...), err
}

// --- editor markdown bridge (shared editor_blocks body) ---

func (c *Client) MarkdownGet(space, objectId string) (string, error) {
	var out struct {
		Content string `json:"content"`
	}
	err := c.do("GET", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId)+"/editor/editor_blocks/markdown", nil, &out)
	return out.Content, err
}

func (c *Client) MarkdownPut(space, objectId, content string) error {
	return c.do("PUT", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId)+"/editor/editor_blocks/markdown",
		map[string]string{"content": content}, nil)
}

func (c *Client) MarkdownAppend(space, objectId, content string) error {
	return c.do("POST", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId)+"/editor/editor_blocks/markdown/append",
		map[string]string{"content": content}, nil)
}

type MarkdownEdit struct {
	OldText    string `json:"oldText"`
	NewText    string `json:"newText"`
	ReplaceAll bool   `json:"replaceAll,omitempty"`
}

func (c *Client) MarkdownPatch(space, objectId string, edits []MarkdownEdit) error {
	return c.do("PATCH", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId)+"/editor/editor_blocks/markdown",
		map[string]any{"edits": edits}, nil)
}

// --- files ---

type FileInfo struct {
	ObjectId  string `json:"objectId"`
	FileId    string `json:"fileId"`
	Name      string `json:"name"`
	VariantOf string `json:"variantOf,omitempty"`
	Size      int64  `json:"size"`
}

func (c *Client) FileList(space string) ([]FileInfo, error) {
	return c.fileList(space, "")
}

func (c *Client) fileList(space, objectId string) ([]FileInfo, error) {
	var out struct {
		Files []FileInfo `json:"files"`
	}
	path := "/v1/spaces/" + seg(space) + "/files"
	if objectId != "" {
		path += "?objectId=" + url.QueryEscape(objectId)
	}
	err := c.do("GET", path, nil, &out)
	return out.Files, err
}

func (c *Client) AttachFile(space, objectId, name string, data []byte) (string, error) {
	return c.attachReader(space, objectId, name, bytes.NewReader(data))
}

func (c *Client) attachReader(space, objectId, name string, src io.Reader) (string, error) {
	req, err := http.NewRequest("POST",
		c.base+"/v1/spaces/"+seg(space)+"/objects/"+seg(objectId)+"/files?name="+url.QueryEscape(name),
		src)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if section, ok := src.(*io.SectionReader); ok {
		req.ContentLength = section.Size()
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 300 {
		return "", decodeError(resp.StatusCode, b)
	}
	var out FileInfo
	if err := json.Unmarshal(b, &out); err != nil {
		return "", err
	}
	if out.FileId == "" {
		return "", fmt.Errorf("upload returned no file id")
	}
	return out.FileId, nil
}

func (c *Client) DownloadFile(space, fileId string) ([]byte, error) {
	var buf bytes.Buffer
	if err := c.downloadTo(space, fileId, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (c *Client) downloadTo(space, fileId string, dst io.Writer) error {
	resp, err := c.hc.Get(c.base + "/v1/spaces/" + seg(space) + "/files/" + seg(fileId) + "/content")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return decodeError(resp.StatusCode, b)
	}
	_, err = io.Copy(dst, resp.Body)
	return err
}

func (c *Client) DeleteFile(space, fileId string) error {
	return c.do("DELETE", "/v1/spaces/"+seg(space)+"/files/"+seg(fileId), nil, nil)
}

// --- devices ---

func (c *Client) RegisterApp(name, version string) error {
	return c.do("PUT", "/v1/devices/me", map[string]any{"apps": map[string]any{name: map[string]any{"version": version}}}, nil)
}

// --- chat (the chat module on a Collab object) ---

// WriteResult is the shared write reply of the module routes.
type WriteResult struct {
	VersionId string   `json:"versionId"`
	ChangeId  string   `json:"changeId"`
	RecordIds []string `json:"recordIds"`
}

// Use the UI's lexicographic attachment order for both pending posts and writes.
func attachmentMap(attachments []map[string]any) map[string]any {
	all := make(map[string]any, len(attachments))
	width := 1
	if len(attachments) >= 10 {
		width = 2
	}
	for i, a := range attachments {
		all[fmt.Sprintf("a%0*d", width, i+1)] = a
	}
	return all
}

// ChatSend posts one message with optional attachment cards.
func (c *Client) ChatSend(space, objectId, text string, agent map[string]any, attachments ...map[string]any) (*WriteResult, error) {
	var out WriteResult
	body := map[string]any{"text": text}
	if agent != nil {
		body["agent"] = agent
	}
	if len(attachments) > 0 {
		body["attachments"] = attachmentMap(attachments)
	}
	return &out, c.do("POST", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId)+"/chat/messages", body, &out)
}

// ChatReact toggles my reaction with emoji on a chat message.
func (c *Client) ChatReact(space, objectId, msgId, emoji string) error {
	return c.do("POST", "/v1/spaces/"+seg(space)+"/objects/"+seg(objectId)+"/chat/messages/"+seg(msgId)+"/reactions/"+seg(emoji), nil, nil)
}

// --- /history (SA5) ---

func (c *Client) ObjectHistory(space, objectId string, limit int) (*pureengine.WireHistoryList, error) {
	if limit <= 0 {
		limit = 200
	}
	var out pureengine.WireHistoryList
	err := c.do("GET", fmt.Sprintf("/v1/spaces/%s/objects/%s/history?limit=%d", seg(space), seg(objectId), limit), nil, &out)
	return &out, err
}

func (c *Client) ObjectHistoryDiff(space, objectId, version string) (*pureengine.WireHistoryDiff, error) {
	var out pureengine.WireHistoryDiff
	err := c.do("GET", fmt.Sprintf("/v1/spaces/%s/objects/%s/history/diff?version=%s", seg(space), seg(objectId), url.QueryEscape(version)), nil, &out)
	return &out, err
}

func (c *Client) ObjectHistoryViewAt(space, objectId, version string) (*pureengine.WireViewAt, error) {
	var out pureengine.WireViewAt
	err := c.do("GET", fmt.Sprintf("/v1/spaces/%s/objects/%s/history/%s", seg(space), seg(objectId), seg(version)), nil, &out)
	return &out, err
}

// --- /v1/local (device-local store) ---

type localCollRef struct {
	Scope   string `json:"scope"`
	SpaceId string `json:"spaceId,omitempty"`
	Name    string `json:"name"`
}

func (c *Client) LocalEnsureCollection(scope, spaceId, name string, indexes []map[string]any) error {
	if c.readOnly {
		return nil
	}
	cacheKey := scope + "|" + spaceId + "|" + name
	if len(indexes) == 0 && c.ensuredLocalColls != nil {
		if _, ok := c.ensuredLocalColls.Load(cacheKey); ok {
			return nil
		}
	}
	body := map[string]any{
		"scope": scope,
		"name":  name,
	}
	if spaceId != "" {
		body["spaceId"] = spaceId
	}
	if len(indexes) > 0 {
		body["indexes"] = indexes
	}
	err := c.do("PUT", "/v1/local/collections", body, nil)
	if err == nil && len(indexes) == 0 && c.ensuredLocalColls != nil {
		c.ensuredLocalColls.Store(cacheKey, struct{}{})
	}
	return err
}

func (c *Client) LocalGet(scope, spaceId, name, id string) (map[string]any, bool, error) {
	var out struct {
		Record map[string]any `json:"record"`
		Doc    map[string]any `json:"doc"`
	}
	err := c.do("POST", "/v1/local/get", map[string]any{
		"coll": localCollRef{Scope: scope, SpaceId: spaceId, Name: name},
		"id":   id,
	}, &out)
	if err != nil {
		if isCode(err, "local.not_found") || isCode(err, "object.not_found") || isCode(err, "not_found") {
			return nil, false, nil
		}
		if ae, ok := err.(*apiError); ok && ae.Status == 404 {
			return nil, false, nil
		}
		return nil, false, err
	}
	if out.Record != nil {
		return out.Record, true, nil
	}
	if out.Doc != nil {
		return out.Doc, true, nil
	}
	return nil, false, nil
}

const (
	localUpsertMaxDocs  = 25
	localUpsertMaxBytes = 256 * 1024
)

func (c *Client) LocalUpsert(scope, spaceId, name string, docs []map[string]any) error {
	if c.readOnly || len(docs) == 0 {
		return nil
	}
	coll := localCollRef{Scope: scope, SpaceId: spaceId, Name: name}
	send := func(batch []map[string]any) error {
		return c.do("POST", "/v1/local/upsert", map[string]any{
			"coll": coll,
			"docs": batch,
		}, nil)
	}
	var lastErr error
	off := 0
	for off < len(docs) {
		end := off
		chunkBytes := 0
		for end < len(docs) && end-off < localUpsertMaxDocs {
			b, err := json.Marshal(docs[end])
			docBytes := len(b)
			if err != nil {
				docBytes = 0
			}
			// Always include at least one doc per chunk even if it exceeds localUpsertMaxBytes.
			if end > off && chunkBytes+docBytes > localUpsertMaxBytes {
				break
			}
			chunkBytes += docBytes
			end++
		}
		chunk := docs[off:end]
		off = end
		err := send(chunk)
		if err == nil {
			continue
		}
		if isLocalDisabled(err) {
			return err
		}
		if len(chunk) == 1 {
			lastErr = err
			continue
		}
		// Fall back per-doc so one oversized/invalid legacy object cannot block sibling cache entries.
		for _, doc := range chunk {
			if derr := send([]map[string]any{doc}); derr != nil {
				if isLocalDisabled(derr) {
					return derr
				}
				lastErr = derr
			}
		}
	}
	return lastErr
}

func (c *Client) LocalQuery(scope, spaceId, name string, filter map[string]any, limit, offset int) ([]map[string]any, bool, error) {
	if limit <= 0 {
		limit = 1000
	}
	body := map[string]any{
		"coll":   localCollRef{Scope: scope, SpaceId: spaceId, Name: name},
		"limit":  limit,
		"offset": offset,
	}
	if filter != nil {
		body["filter"] = filter
	}
	var out queryResult
	if err := c.do("POST", "/v1/local/query", body, &out); err != nil {
		if ae, ok := err.(*apiError); ok && ae.Status == 404 {
			return nil, false, nil
		}
		return nil, false, err
	}
	return out.Records, out.HasNext, nil
}

func (c *Client) LocalQueryAll(scope, spaceId, name string, filter map[string]any) ([]map[string]any, error) {
	const page = 1000
	var all []map[string]any
	offset := 0
	for {
		rows, hasNext, err := c.LocalQuery(scope, spaceId, name, filter, page, offset)
		if err != nil {
			return nil, err
		}
		all = append(all, rows...)
		// any v0.7.3 omits hasNext on /v1/local/query; keep paging while full pages arrive.
		if len(rows) == 0 || (!hasNext && len(rows) < page) {
			return all, nil
		}
		offset += len(rows)
	}
}

func (c *Client) LocalDelete(scope, spaceId, name string, ids []string) error {
	if c.readOnly || len(ids) == 0 {
		return nil
	}
	return c.do("POST", "/v1/local/delete", map[string]any{
		"coll": localCollRef{Scope: scope, SpaceId: spaceId, Name: name},
		"ids":  ids,
	}, nil)
}
