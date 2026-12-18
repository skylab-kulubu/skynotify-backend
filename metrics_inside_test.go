package main

import (
	"bytes"
	"io"
	"net"
	"net/http"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

// testFromInside sends req to app as a caller inside the container does: over
// a real connection from 127.0.0.1. /v1/metrics answers no other peer, and
// app.Test's connection has none.
func testFromInside(app *fiber.App, req *http.Request) (*http.Response, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	server := &fasthttp.Server{Handler: app.Handler()}
	go server.Serve(listener) // Shutdown below ends it
	defer server.Shutdown()
	req.URL.Scheme, req.URL.Host, req.RequestURI, req.Close = "http", listener.Addr().String(), "", true
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	return response, nil
}
