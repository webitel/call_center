package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"github.com/go-gorp/gorp"
	"github.com/lib/pq"
	"github.com/webitel/call_center/model"
	"io"
	"net"
	"net/http"
	"reflect"
)

type PostgresJSONDialect struct {
	gorp.PostgresDialect
}

const ForeignKeyViolationErrorCode = pq.ErrorCode("23503")
const DuplicationViolationErrorCode = pq.ErrorCode("23505")
const FromTriggerValidationErrorCode = pq.ErrorCode("09000")

func (d PostgresJSONDialect) ToSqlType(val reflect.Type, maxsize int, isAutoIncr bool) string {
	if val == reflect.TypeOf(model.StringInterface{}) {
		return "JSONB"
	}
	return d.PostgresDialect.ToSqlType(val, maxsize, isAutoIncr)
}

func extractCodeFromErr(err error) int {
	code := http.StatusInternalServerError

	if err == sql.ErrNoRows {
		code = http.StatusNotFound
	} else if e, ok := err.(*pq.Error); ok {
		switch e.Code {
		case ForeignKeyViolationErrorCode, DuplicationViolationErrorCode, FromTriggerValidationErrorCode:
			code = http.StatusBadRequest
		}
	}
	return code
}

// isTransientDBError reports errors after which the same call can be retried: lost connection,
// serialization failure, deadlock, lock or statement timeout, server shutdown.
func isTransientDBError(err error) bool {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch pqErr.Code {
		case "40001", "40P01", "53300", "55P03", "57014", "57P01", "57P02", "57P03":
			return true
		}

		return pqErr.Code.Class() == "08"
	}

	var netErr net.Error

	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}
