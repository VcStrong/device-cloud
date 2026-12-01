// Package errs 定义统一错误码（REQ-020）。服务层返回 *Error，API 层按 HTTP 状态和 code 包装。
package errs

import (
	"errors"
	"fmt"
	"net/http"
)

// 错误码，与 docs/openapi.yaml 一致。
const (
	CodeOK            = 0
	CodeBadRequest    = 40001
	CodeUnauthorized  = 40101
	CodeForbidden     = 40301
	CodeNotFound      = 40401
	CodeLeaseConflict = 40901
	CodeUnavailable   = 40902
	CodeReserved      = 40903
	CodeInvalidFile   = 42201
	CodeTooMany       = 42901
	CodeInternal      = 50001
	CodeDeviceFailed  = 50201
)

// Error 带 HTTP 状态和业务码的错误。
type Error struct {
	HTTP int
	Code int
	Msg  string
	Data any // 可选，随错误一起返回（例如批量租约的逐台结果）
}

func (e *Error) Error() string { return fmt.Sprintf("%d %s", e.Code, e.Msg) }

func New(httpStatus, code int, format string, a ...any) *Error {
	return &Error{HTTP: httpStatus, Code: code, Msg: fmt.Sprintf(format, a...)}
}

func BadRequest(format string, a ...any) *Error {
	return New(http.StatusBadRequest, CodeBadRequest, format, a...)
}
func Unauthorized(format string, a ...any) *Error {
	return New(http.StatusUnauthorized, CodeUnauthorized, format, a...)
}
func Forbidden(format string, a ...any) *Error {
	return New(http.StatusForbidden, CodeForbidden, format, a...)
}
func NotFound(format string, a ...any) *Error {
	return New(http.StatusNotFound, CodeNotFound, format, a...)
}
func LeaseConflict(format string, a ...any) *Error {
	return New(http.StatusConflict, CodeLeaseConflict, format, a...)
}
func Unavailable(format string, a ...any) *Error {
	return New(http.StatusConflict, CodeUnavailable, format, a...)
}
func Reserved(format string, a ...any) *Error {
	return New(http.StatusConflict, CodeReserved, format, a...)
}
func InvalidFile(format string, a ...any) *Error {
	return New(http.StatusUnprocessableEntity, CodeInvalidFile, format, a...)
}
func TooMany(format string, a ...any) *Error {
	return New(http.StatusTooManyRequests, CodeTooMany, format, a...)
}
func Internal(format string, a ...any) *Error {
	return New(http.StatusInternalServerError, CodeInternal, format, a...)
}
func DeviceFailed(format string, a ...any) *Error {
	return New(http.StatusBadGateway, CodeDeviceFailed, format, a...)
}

// As 把任意错误转成 *Error；不是 *Error 的按 50001 处理（不暴露内部堆栈）。
func As(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Internal("服务器内部错误")
}

// Is 判断错误码。
func Is(err error, code int) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
