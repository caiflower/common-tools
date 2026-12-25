/*
 * Copyright 2024 caiflower Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package http1

import (
	"context"

	"github.com/caiflower/common-tools/web/app"
	"github.com/caiflower/common-tools/web/app/server/config"
	"github.com/caiflower/common-tools/web/common/bytestr"
	errs "github.com/caiflower/common-tools/web/common/errors"
	"github.com/caiflower/common-tools/web/network"
	"github.com/caiflower/common-tools/web/protocol/http1/req"
	"github.com/caiflower/common-tools/web/protocol/suite"
)

var (
	errIdleTimeout  = errs.New(errs.ErrIdleTimeout, errs.ErrorTypePrivate, nil)
	errParseRequest = errs.NewPrivate("parseRequest failed")
)

type Server struct {
	suite.Core
	config.Options
}

func (s *Server) Serve(c context.Context, conn network.Conn) (err error) {
	var (
		zr              network.Reader
		connRequestNum  = uint64(0)
		zw              network.Writer
		isHTTP11        bool
		connectionClose bool
	)

	ctx := s.GetCtxPool().Get().(*app.RequestCtx)
	ctx = ctx.SetConn(conn).SetContext(c)
	zr = ctx.GetReader()
	zw = ctx.GetWriter()

	defer func() {
		ctx.Reset()
		ctx.SetContext(nil)
		s.GetCtxPool().Put(ctx)
		_ = conn.Close()
	}()

	for {
		connRequestNum++

		// If this is a keep-alive connection we want to try and read the first bytes
		// within the idle time.
		if connRequestNum > 1 {
			_ = ctx.GetConn().SetReadTimeout(s.IdleTimeout)

			_, err = zr.Peek(4)
			// This is not the first request, and we haven't read a single byte
			// of a new request yet. This means it's just a keep-alive connection
			// closing down either because the remote closed it or because
			// or a read timeout on our side. Either way just close the connection
			// and don't return any error response.
			if err != nil {
				err = errIdleTimeout
				return
			}

			// Reset the real read timeout for the coming request
			_ = ctx.GetConn().SetReadTimeout(s.ReadTimeout)
		}

		if s.DisableHeaderNamesNormalizing {
			ctx.Request.Header.DisableNormalizing()
			ctx.Response.Header.DisableNormalizing()
		}

		if err = req.ReadHeaderWithLimit(&ctx.Request.Header, zr, s.MaxHeaderBytes); err == nil {
			// Read body
			//if s.StreamRequestBody {
			//	err = req.ReadBodyStream(&ctx.Request, zr, s.MaxRequestBodySize, s.GetOnly, !s.DisablePreParseMultipartForm)
			//} else {
			err = req.ReadLimitBody(&ctx.Request, zr, s.MaxRequestBodySize, false, false)
			if err != nil {
				return
			}
		}

		connectionClose = s.DisableKeepalive || ctx.Request.Header.ConnectionClose()
		isHTTP11 = ctx.Request.Header.IsHTTP11()

		s.Core.Serve(ctx)
		if err != nil {
			s.GetLogger().Error("GetHttpRequest failed. Error: %s", err.Error())
			err = errParseRequest
			return
		}

		if !s.IsRunning() {
			connectionClose = true
		}

		connectionClose = connectionClose || ctx.Response.ConnectionClose()
		if connectionClose {
			ctx.Response.Header.SetCanonical(bytestr.StrConnection, bytestr.StrClose)
		} else if !isHTTP11 {
			ctx.Response.Header.SetCanonical(bytestr.StrConnection, bytestr.StrKeepAlive)
		}

		err = writeResponse(ctx, zw)
		if err != nil {
			return
		}

		_ = zw.Flush()
		_ = zr.Release()
		ctx.Reset()
		ctx.SetContext(c)
	}
}

func writeResponse(ctx *app.RequestCtx, w network.Writer) error {
	// Skip default response writing logic if it has been hijacked
	if ctx.Response.GetHijackWriter() != nil {
		return ctx.Response.GetHijackWriter().Finalize()
	}

	resp := &ctx.Response

	body := resp.Body()
	bodyLen := len(body)
	resp.Header.SetContentLength(bodyLen)

	header := resp.Header.Header()
	_, err := w.WriteBinary(header)
	if err != nil {
		return err
	}

	resp.Header.SetHeaderLength(len(header))
	// Write body
	if bodyLen > 0 {
		_, err = w.WriteBinary(body)
	}
	return err
}
