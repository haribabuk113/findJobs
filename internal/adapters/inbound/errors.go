package inbound

import (
	"errors"
	"fmt"
	"net/http"

	"findJobs/internal/adapters"
	domainaccount "findJobs/internal/domain/account"
	domainadmin "findJobs/internal/domain/admin"
	domainapplications "findJobs/internal/domain/applications"
	domainauth "findJobs/internal/domain/auth"
	domaincompanies "findJobs/internal/domain/companies"
	domainjobs "findJobs/internal/domain/jobs"
	domainpayments "findJobs/internal/domain/payments"
	domainprofiles "findJobs/internal/domain/profiles"
	domainreference "findJobs/internal/domain/reference"
	domainsettings "findJobs/internal/domain/settings"

	"github.com/gin-gonic/gin"
)

// One error mapper for every handler, so a domain error gets the same status
// wherever it surfaces (a profile save can fail with a reference or company
// error, a job post with a payments one). Anything unknown is a 500 whose
// cause goes to ctx.Errors (the request log), never to the client.

// respond writes result, or the mapped error. Responses are per user or
// change at any moment, so they are never share-cached.
func respond(ctx *gin.Context, status int, message string, result any, err error) {
	if err != nil {
		failErr(ctx, err)
		return
	}
	ctx.Header("Cache-Control", "private, no-store")
	ctx.JSON(status, adapters.BuildResponse(message, result, nil))
}

// fail writes an error envelope with the given status.
func fail(ctx *gin.Context, status int, err error) {
	failWith(ctx, status, nil, err)
}

func failWith(ctx *gin.Context, status int, data any, err error) {
	ctx.JSON(status, adapters.BuildErrorResponse(fmt.Sprintf("%d %s", status, http.StatusText(status)), data, err))
}

// failErr maps a domain error to its status and exposes only the matched domain error.
func failErr(ctx *gin.Context, err error) {
	if payment, ok := errors.AsType[*domainapplications.PaymentRequiredError](err); ok {
		failWith(ctx, http.StatusPaymentRequired, payment, payment)
		return
	}
	if payment, ok := errors.AsType[*domainjobs.PaymentRequiredError](err); ok {
		failWith(ctx, http.StatusPaymentRequired, payment, payment)
		return
	}
	if consent, ok := errors.AsType[*domainaccount.ConsentRequiredError](err); ok {
		failWith(ctx, http.StatusForbidden, gin.H{"required_documents": consent.Documents}, consent)
		return
	}
	if soleAdmin, ok := errors.AsType[*domainaccount.SoleAdminError](err); ok {
		failWith(ctx, http.StatusConflict, gin.H{"companies": soleAdmin.Companies}, soleAdmin)
		return
	}
	for _, group := range domainErrorResponses {
		for _, match := range group.matchers {
			if publicErr := match(err); publicErr != nil {
				fail(ctx, group.status, publicErr)
				return
			}
		}
	}
	ctx.Error(err)
	fail(ctx, http.StatusInternalServerError, errors.New("internal error"))
}

var domainErrorResponses = []struct {
	status   int
	matchers []func(error) error
}{
	{http.StatusBadRequest, []func(error) error{
		matchDomainError[*domainaccount.ValidationError],
		matchDomainError[*domainadmin.ValidationError],
		matchDomainError[*domainapplications.ValidationError],
		matchDomainError[*domainauth.ValidationError],
		matchDomainError[*domaincompanies.ValidationError],
		matchDomainError[*domainjobs.ValidationError],
		matchDomainError[*domainpayments.ValidationError],
		matchDomainError[*domainprofiles.ValidationError],
		matchDomainError[*domainreference.ValidationError],
		matchDomainError[*domainsettings.ValidationError],
	}},
	{http.StatusUnauthorized, []func(error) error{
		matchDomainError[*domainauth.UnauthorizedError],
	}},
	{http.StatusForbidden, []func(error) error{
		matchDomainError[*domaincompanies.ForbiddenError],
		matchDomainError[*domainjobs.ForbiddenError],
	}},
	{http.StatusNotFound, []func(error) error{
		matchDomainError[*domainadmin.NotFoundError],
		matchDomainError[*domainapplications.NotFoundError],
		matchDomainError[*domainauth.NotFoundError],
		matchDomainError[*domaincompanies.NotFoundError],
		matchDomainError[*domainjobs.NotFoundError],
		matchDomainError[*domainprofiles.NotFoundError],
		matchDomainError[*domainreference.NotFoundError],
	}},
	{http.StatusConflict, []func(error) error{
		matchDomainError[*domainadmin.ConflictError],
		matchDomainError[*domainapplications.ConflictError],
		matchDomainError[*domaincompanies.ConflictError],
		matchDomainError[*domainjobs.ConflictError],
		matchDomainError[*domainprofiles.ConflictError],
		matchDomainError[*domainreference.ConflictError],
	}},
	{http.StatusServiceUnavailable, []func(error) error{
		matchDomainError[*domainpayments.UnavailableError],
	}},
}

func matchDomainError[T error](err error) error {
	if matched, ok := errors.AsType[T](err); ok {
		return matched
	}
	return nil
}
