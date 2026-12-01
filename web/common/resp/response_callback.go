/*
 * Copyright 2025 caiflower Authors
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

package resp

import (
	"net/http"

	golocalv1 "github.com/caiflower/common-tools/pkg/golocal/v1"
	"github.com/caiflower/common-tools/pkg/logger"
	"github.com/caiflower/common-tools/web/app"
	"github.com/caiflower/common-tools/web/common/e"
)

var DefaultResultCallback = func(ctx *app.RequestContext) bool {
	if ctx.IsAbort() {
		return false
	}

	if err := ctx.GetError(); err != nil {
		if err.IsInternalError() {
			logger.Error("handle request failed. Error: %s", err.Error())
		}

		res := Result{
			RequestID: golocalv1.GetTraceID(),
			Error:     &e.Error{Code: err.GetCode(), Message: err.GetMessage(), Type: err.GetType(), Cause: err.GetCause()},
		}
		if ctx.IsRestful() {
			ctx.JSON(err.GetCode(), res)
		} else {
			ctx.JSON(http.StatusOK, res)
		}
	} else {
		res := Result{
			RequestID: golocalv1.GetTraceID(),
			Data:      ctx.GetData(),
		}
		ctx.JSON(http.StatusOK, res)
	}
	return false
}
