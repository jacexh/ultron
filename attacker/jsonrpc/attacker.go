package jsonrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jacexh/ultron/v3"
)

type (
	// JSONRPCAttacker jsonrpc 2.0 over http
	JSONRPCAttacker struct {
		id            int32
		client        *http.Client
		endpoint      string
		method        string
		prepareFunc   PrepareFunc
		checkFuncs    []CheckFunc
		unmarshalFunc UnmarshalFunc
	}

	// Request is http schema for jsonrpc 2.0
	Request struct {
		ID      *int32      `json:"id,omitempty"`
		Version string      `json:"jsonrpc"`
		Method  string      `json:"method"`
		Params  interface{} `json:"params,omitempty"`
	}

	// Response is reply schema for jsonrpc 2.0
	Response struct {
		Version string          `json:"jsonrpc"`
		Result  json.RawMessage `json:"result,omitempty"`
		Error   *ErrorDetails   `json:"error,omitempty"`
	}

	// ErrorDetails is error schema for jsonrpc 2.0
	ErrorDetails struct {
		Code    int         `json:"code"`
		Message string      `json:"message"`
		Data    interface{} `json:"data,omitempty"`
	}

	// PrepareFunc return the params of jsonrpc method
	PrepareFunc func(context.Context) interface{}

	// UnmarshalFunc how to convert response.result to golang struct
	UnmarshalFunc func([]byte) (interface{}, error)

	// CheckFunc checks that the result of a reply meets expectations. It
	// receives what the UnmarshalFunc returned, or, when the JSONRPCAttacker
	// has none, the result as it came: a json.RawMessage.
	CheckFunc func(context.Context, interface{}) error

	// Option ...
	Option func(*JSONRPCAttacker)

	// StatusError is the Failure of a reply whose HTTP status is not 2xx
	// and whose body carries no JSON-RPC error.
	StatusError struct {
		StatusCode int
	}
)

var (
	defaultHTTPClient = &http.Client{
		Timeout: 45 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			DisableKeepAlives:     false,
			MaxIdleConns:          1000,
			MaxIdleConnsPerHost:   1000,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}

	_ ultron.Attacker = (*JSONRPCAttacker)(nil)
)

func (e *StatusError) Error() string {
	return fmt.Sprintf("jsonrpc: HTTP status %d", e.StatusCode)
}

func (res *Response) Err() error {
	if res.Error == nil {
		return nil
	}
	return res.Error
}

// Error  impl error interface
func (e *ErrorDetails) Error() string {
	return fmt.Sprintf("%d: %s", e.Code, e.Message)
}

// NewJSONRPCAttacker init a jsonrpc attacker
func NewJSONRPCAttacker(endpoint, method string, opts ...Option) *JSONRPCAttacker {
	attacker := &JSONRPCAttacker{
		client:     defaultHTTPClient,
		method:     method,
		endpoint:   endpoint,
		checkFuncs: make([]CheckFunc, 0),
	}

	attacker.Apply(opts...)
	return attacker
}

func (j *JSONRPCAttacker) Name() string {
	return j.method
}

// Fire makes one call. It is a Failure when the call cannot be made, when
// the HTTP status is not 2xx, when the reply is not a JSON-RPC response or
// carries an error, and when the UnmarshalFunc or a CheckFunc returns an
// error. The body is read to its end whatever the outcome, so the connection
// serves the next call.
func (j *JSONRPCAttacker) Fire(ctx context.Context) error {
	if j.prepareFunc == nil {
		panic("call Apply(WithPrepareFunc()) first")
	}

	v := atomic.AddInt32(&j.id, 1)
	payload := &Request{
		ID:      &v,
		Version: "2.0",
		Method:  j.method,
		Params:  j.prepareFunc(ctx),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, j.endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "github.com/jacexh/ultron")
	res, err := j.client.Do(req)
	if err != nil {
		return err
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		return err
	}

	resObj := new(Response)
	err = json.Unmarshal(body, resObj)
	if res.StatusCode/100 != 2 {
		// A server may send the JSON-RPC error with a status such as 500:
		// the error tells more than the status.
		if err == nil && resObj.Error != nil {
			return resObj.Error
		}
		return &StatusError{StatusCode: res.StatusCode}
	}
	if err != nil {
		return err
	}
	if err = resObj.Err(); err != nil {
		return err
	}
	if len(resObj.Result) == 0 {
		return errors.New("jsonrpc: the reply has neither a result nor an error")
	}

	var result interface{} = resObj.Result
	if j.unmarshalFunc != nil {
		if result, err = j.unmarshalFunc(resObj.Result); err != nil {
			return err
		}
	}
	for _, checker := range j.checkFuncs {
		if err := checker(ctx, result); err != nil {
			return err
		}
	}
	return nil
}

func (j *JSONRPCAttacker) Apply(opts ...Option) {
	for _, opt := range opts {
		opt(j)
	}
}

func WithPrepareFunc(fn PrepareFunc) Option {
	return func(j *JSONRPCAttacker) {
		if fn != nil {
			j.prepareFunc = fn
		}
	}
}

// WithCheckFuncs adds checks of the result; they run on every reply without
// a JSON-RPC error, in order, and the first error is the Failure.
func WithCheckFuncs(checks ...CheckFunc) Option {
	return func(j *JSONRPCAttacker) {
		for _, check := range checks {
			if check == nil {
				panic("invalid check function")
			}
			j.checkFuncs = append(j.checkFuncs, check)
		}
	}
}

func WithClient(client *http.Client) Option {
	return func(j *JSONRPCAttacker) {
		if client != nil {
			j.client = client
		}
	}
}

// WithTimeout sets the time limit of each call, as http.Client.Timeout. On
// the default client, which every JSONRPCAttacker shares, it gives the
// JSONRPCAttacker a copy of its own first, still sharing the connection
// pool.
func WithTimeout(d time.Duration) Option {
	return func(j *JSONRPCAttacker) {
		if j.client == defaultHTTPClient {
			c := *defaultHTTPClient
			j.client = &c
		}
		j.client.Timeout = d
	}
}

func WithUnmarshalFunc(fn UnmarshalFunc) Option {
	return func(j *JSONRPCAttacker) {
		if fn != nil {
			j.unmarshalFunc = fn
		}
	}
}
