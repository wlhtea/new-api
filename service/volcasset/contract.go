package volcasset

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

// ContractError is an error rendered in the official Volcengine envelope.
// Gateway-level errors carry CodeN and omit Data; business-level errors carry
// Data (nil renders as JSON null, matching the official body format).
// Stage reproduces the official ResponseMetadata key sets: stage 0 errors echo
// only the request parameters that exist (missing Action/Version), stage 1
// errors additionally omit Service/Region (header-parse failures), stage 2
// errors echo the full five-key metadata.
type ContractError struct {
	Status  int
	CodeN   int
	Code    string
	Message string
	Data    map[string]string
	Stage   int
}

func (e *ContractError) Error() string { return e.Code + ": " + e.Message }

func (e *ContractError) errorObject() json.RawMessage {
	if e.CodeN != 0 {
		return EncodeObject([]Field{
			{Key: "CodeN", Value: mustJSON(e.CodeN)},
			{Key: "Code", Value: mustJSON(e.Code)},
			{Key: "Message", Value: mustJSON(e.Message)},
		})
	}
	if e.Data == nil {
		return EncodeObject([]Field{
			{Key: "Code", Value: mustJSON(e.Code)},
			{Key: "Message", Value: mustJSON(e.Message)},
			{Key: "Data", Value: json.RawMessage("null")},
		})
	}
	data := make([]Field, 0, len(e.Data))
	for key, value := range e.Data {
		data = append(data, Field{Key: key, Value: mustJSON(value)})
	}
	return EncodeObject([]Field{
		{Key: "Code", Value: mustJSON(e.Code)},
		{Key: "Message", Value: mustJSON(e.Message)},
		{Key: "Data", Value: EncodeObject(data)},
	})
}

func contractMissingParameter(name string) *ContractError {
	return &ContractError{
		Status:  400,
		Code:    "MissingParameter." + name,
		Message: "The required parameter " + name + " is missing.",
		Data:    map[string]string{"__Message.parameter": name},
	}
}

func contractInvalidParameter(name string) *ContractError {
	return &ContractError{
		Status:  400,
		Code:    "InvalidParameter." + name,
		Message: "The specified parameter " + name + " is invalid.",
		Data:    map[string]string{"__Message.parameter": name},
	}
}

func contractInvalidParameterMessage(name, message string) *ContractError {
	return &ContractError{Status: 400, Code: "InvalidParameter." + name, Message: message}
}

func contractBodyFormat() *ContractError {
	return &ContractError{Status: 400, Code: "InvalidParameter.BodyFormat", Message: "The format of parameter in body is invalid."}
}

func contractInvalidAction() *ContractError {
	return &ContractError{Status: 400, Code: "InvalidAction", Message: "The specified action is invalid."}
}

// Gateway ladder errors (CodeN set), in the official order of checks.

func GatewayMissingActionParameter() *ContractError {
	return &ContractError{Status: 400, CodeN: 100002, Code: "MissingParameter", Message: "The request is missing Action parameter.", Stage: 1}
}

func GatewayMissingVersionParameter() *ContractError {
	return &ContractError{Status: 400, CodeN: 100002, Code: "MissingParameter", Message: "The request is missing Version parameter.", Stage: 1}
}

func GatewayInvalidCredential() *ContractError {
	return &ContractError{Status: 400, CodeN: 100025, Code: "InvalidCredential", Message: "Invalid credential in 'Authorization', Pls check your authorization header.", Stage: 1}
}

func GatewayInvalidAuthorization() *ContractError {
	return &ContractError{Status: 400, CodeN: 100024, Code: "InvalidAuthorization", Message: "Invalid 'Authorization' header, Pls check your authorization header.", Stage: 1}
}

func GatewayMissingTimestamp() *ContractError {
	return &ContractError{Status: 400, CodeN: 100004, Code: "MissingRequestInfo", Message: "The request is missing timestamp information.", Stage: 1}
}

// GatewayInvalidTimestampParse is the header-parse-stage timestamp failure
// (garbage X-Date): official responds with the expiry message and a four-key
// metadata set.
func GatewayInvalidTimestampParse() *ContractError {
	return &ContractError{Status: 400, CodeN: 100006, Code: "InvalidTimestamp", Message: "The Signature of the request is expired", Stage: 1}
}

func GatewayServiceNotFound(service string) *ContractError {
	return &ContractError{Status: 404, CodeN: 100007, Code: "ServiceNotFound", Message: "This service[" + service + "] not found."}
}

func GatewayInvalidActionOrVersion(action, version string) *ContractError {
	return &ContractError{Status: 404, CodeN: 100008, Code: "InvalidActionOrVersion", Message: "Could not find operation " + action + " for version " + version}
}

func GatewaySignatureExpired() *ContractError {
	return &ContractError{Status: 400, CodeN: 100006, Code: "InvalidTimestamp", Message: "The Signature of the request is expired"}
}

func GatewayInvalidEndpoint() *ContractError {
	return &ContractError{Status: 400, CodeN: 100031, Code: "InvalidEndpoint", Message: "The requested endpoint is invalid or does not match the requested service or region."}
}

func GatewayInvalidAccessKey(accessKey string) *ContractError {
	return &ContractError{Status: 401, CodeN: 100009, Code: "InvalidAccessKey", Message: "The security token[" + accessKey + "] included in the request is invalid."}
}

func GatewaySignatureDoesNotMatch() *ContractError {
	return &ContractError{Status: 401, CodeN: 100010, Code: "SignatureDoesNotMatch", Message: "The request signature we calculated does not match the signature you provided. Check your Secret Access Key and signing method. Consult the service documentation for details."}
}

// Business errors used by the relay.

func ContractAccessDenied(service, action, account, project string) *ContractError {
	if account == "" {
		account = "0"
	}
	if service == "" {
		service = "ark"
	}
	return &ContractError{
		Status:  403,
		CodeN:   100013,
		Code:    "AccessDenied",
		Message: fmt.Sprintf("User is not authorized to perform: %s:%s on resource: trn:iam::%s:project/%s", service, action, account, project),
	}
}

func ContractGroupNotFound(id string) *ContractError {
	return &ContractError{
		Status:  404,
		Code:    "NotFound.group_id",
		Message: "The specified asset_group " + id + " is not found.",
		Data:    map[string]string{"__Message.parameter": "group_id", "__Message.resourceContent": id, "__Message.resourceType": "asset_group"},
	}
}

func ContractAssetNotFound(id string) *ContractError {
	return &ContractError{
		Status:  404,
		Code:    "NotFound.asset_id",
		Message: "The specified asset " + id + " is not found.",
		Data:    map[string]string{"__Message.parameter": "asset_id", "__Message.resourceContent": id, "__Message.resourceType": "asset"},
	}
}

func ContractVisualTokenNotFound(token string) *ContractError {
	return &ContractError{
		Status:  404,
		Code:    "NotFound." + token,
		Message: "The specified token Visual Face token is not found.",
		Data:    map[string]string{"__Message.parameter": token, "__Message.resourceContent": "Visual Face token", "__Message.resourceType": "token"},
	}
}

func contractLimitExceeded(maxWindow int64, resourceType, docID string, pageNumber, pageSize int64) *ContractError {
	requested := pageNumber * pageSize
	doc := "https://docs.volcengine.com/docs/82379/" + docID
	return &ContractError{
		Status:  400,
		Code:    "LimitExceeded.PageNumberPagination",
		Message: fmt.Sprintf("The requested page window exceeds the maximum of %d for %s. Use MaxResults for the first request and NextToken for subsequent requests. See the pagination guide: %s", maxWindow, resourceType, doc),
		Data: map[string]string{
			"Documentation":       doc,
			"MaxPageWindow":       fmt.Sprintf("%d", maxWindow),
			"PageNumber":          fmt.Sprintf("%d", pageNumber),
			"PageSize":            fmt.Sprintf("%d", pageSize),
			"RequestedPageWindow": fmt.Sprintf("%d", requested),
			"ResourceType":        resourceType,
		},
	}
}

// Typed, canonical request bodies. Decoding with encoding/json reproduces the
// official backend semantics: case-insensitive key matching, last duplicate
// wins, first UnmarshalTypeError in document order is reported, and null
// leaves pointer fields unset. Required-field presence is checked separately
// on the exact-case raw keys, mirroring the official gateway.

type GroupsFilter struct {
	GroupType *string  `json:"GroupType,omitempty"`
	GroupIds  []string `json:"GroupIds,omitempty"`
	Name      *string  `json:"Name,omitempty"`
}

type GroupsListRequest struct {
	Filter      *GroupsFilter `json:"Filter,omitempty"`
	NextToken   *string       `json:"NextToken,omitempty"`
	MaxResults  *int32        `json:"MaxResults,omitempty"`
	SortBy      *string       `json:"SortBy,omitempty"`
	SortOrder   *string       `json:"SortOrder,omitempty"`
	PageNumber  *int64        `json:"PageNumber,omitempty"`
	PageSize    *int64        `json:"PageSize,omitempty"`
	ProjectName *string       `json:"ProjectName,omitempty"`
}

type AssetsFilter struct {
	GroupType *string  `json:"GroupType,omitempty"`
	GroupIds  []string `json:"GroupIds,omitempty"`
	Name      *string  `json:"Name,omitempty"`
	Statuses  []string `json:"Statuses,omitempty"`
}

type AssetsListRequest struct {
	Filter      *AssetsFilter `json:"Filter,omitempty"`
	NextToken   *string       `json:"NextToken,omitempty"`
	MaxResults  *int32        `json:"MaxResults,omitempty"`
	SortBy      *string       `json:"SortBy,omitempty"`
	SortOrder   *string       `json:"SortOrder,omitempty"`
	PageNumber  *int64        `json:"PageNumber,omitempty"`
	PageSize    *int64        `json:"PageSize,omitempty"`
	ProjectName *string       `json:"ProjectName,omitempty"`
}

type AssetGroupIDRequest struct {
	Id          *string `json:"Id,omitempty"`
	ProjectName *string `json:"ProjectName,omitempty"`
}

type CreateAssetGroupRequest struct {
	Name        *string `json:"Name,omitempty"`
	Description *string `json:"Description,omitempty"`
	GroupType   *string `json:"GroupType,omitempty"`
	ProjectName *string `json:"ProjectName,omitempty"`
}

type UpdateAssetGroupRequest struct {
	Id          *string `json:"Id,omitempty"`
	Name        *string `json:"Name,omitempty"`
	Description *string `json:"Description,omitempty"`
	ProjectName *string `json:"ProjectName,omitempty"`
}

type CreateAssetRequest struct {
	GroupId     *string `json:"GroupId,omitempty"`
	URL         *string `json:"URL,omitempty"`
	AssetType   *string `json:"AssetType,omitempty"`
	Name        *string `json:"Name,omitempty"`
	ProjectName *string `json:"ProjectName,omitempty"`
}

type UpdateAssetRequest struct {
	Id          *string `json:"Id,omitempty"`
	Name        *string `json:"Name,omitempty"`
	ProjectName *string `json:"ProjectName,omitempty"`
}

type VisualSessionRequest struct {
	CallbackURL *string `json:"CallbackURL,omitempty"`
	ProjectName *string `json:"ProjectName,omitempty"`
}

type VisualResultRequest struct {
	BytedToken  *string `json:"BytedToken,omitempty"`
	ProjectName *string `json:"ProjectName,omitempty"`
}

// ContractRequest is the validated view of one inbound asset request.
type ContractRequest struct {
	Action        string
	Project       string
	GroupsList    *GroupsListRequest
	AssetsList    *AssetsListRequest
	GroupID       string
	AssetID       string
	CreateGroup   *CreateAssetGroupRequest
	UpdateGroup   *UpdateAssetGroupRequest
	CreateAsset   *CreateAssetRequest
	UpdateAsset   *UpdateAssetRequest
	VisualSession *VisualSessionRequest
	VisualResult  *VisualResultRequest
	VisualToken   string
}

// ContractOptions carries the channel context used during validation.
type ContractOptions struct {
	Project  string // channel project (injected as ProjectName)
	Account  string // backend account id used in AccessDenied resources
	Service  string // service used in AccessDenied actions (ark or dramart)
}

// ForwardBody renders the canonical upstream body: only known keys, canonical
// spellings, no model field, and the channel project injected.
func (r *ContractRequest) ForwardBody() []byte {
	project := ptr(r.Project)
	var value any
	switch {
	case r.GroupsList != nil:
		r.GroupsList.ProjectName = project
		value = r.GroupsList
	case r.AssetsList != nil:
		r.AssetsList.ProjectName = project
		value = r.AssetsList
	case r.CreateGroup != nil:
		r.CreateGroup.ProjectName = project
		value = r.CreateGroup
	case r.UpdateGroup != nil:
		r.UpdateGroup.ProjectName = project
		value = r.UpdateGroup
	case r.CreateAsset != nil:
		r.CreateAsset.ProjectName = project
		value = r.CreateAsset
	case r.UpdateAsset != nil:
		r.UpdateAsset.ProjectName = project
		value = r.UpdateAsset
	case r.VisualSession != nil:
		r.VisualSession.ProjectName = project
		value = r.VisualSession
	case r.VisualResult != nil:
		r.VisualResult.BytedToken = ptr(r.VisualToken)
		r.VisualResult.ProjectName = project
		value = r.VisualResult
	default:
		id := r.GroupID
		if r.AssetID != "" {
			id = r.AssetID
		}
		value = &AssetGroupIDRequest{Id: ptr(id), ProjectName: project}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return []byte("{}")
	}
	return encoded
}

func ptr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

var (
	groupTypeEnum = map[string]bool{"AIGC": true, "Public": true, "LivenessFace": true}
	groupSortBy   = map[string]bool{"CreateTime": true, "UpdateTime": true}
	assetSortBy   = map[string]bool{"CreateTime": true, "UpdateTime": true, "GroupId": true}
	sortOrderEnum = map[string]bool{"Asc": true, "Desc": true}
	assetTypeEnum = map[string]bool{"Image": true, "Video": true, "Audio": true}
)

const (
	groupPageWindowMax = 10000
	assetPageWindowMax = 20000
	groupDocID         = "2318272"
	assetDocID         = "2318273"
)

// ValidateAssetContract validates one inbound request body against the
// official contract and returns the canonical request, or the exact official
// error the gateway must reproduce locally.
func ValidateAssetContract(action string, body []byte, opts ContractOptions) (*ContractRequest, *ContractError) {
	if offending := scanProjectName(body, opts.Project); offending != nil {
		return nil, ContractAccessDenied(opts.Service, action, opts.Account, *offending)
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		trimmed = "{}"
	}
	var rawFields []Field
	if fields, err := ParseObject([]byte(trimmed)); err != nil {
		return nil, contractBodyFormat()
	} else {
		rawFields = fields
	}

	decode := func(target any) *ContractError {
		if err := json.Unmarshal([]byte(trimmed), target); err != nil {
			return decodeError(err)
		}
		return nil
	}

	switch action {
	case "ListAssetGroups":
		req := &GroupsListRequest{}
		if contractErr := decode(req); contractErr != nil {
			return nil, contractErr
		}
		return validateGroupsList(req, rawFields, opts)
	case "ListAssets":
		req := &AssetsListRequest{}
		if contractErr := decode(req); contractErr != nil {
			return nil, contractErr
		}
		return validateAssetsList(req, rawFields, opts)
	case "GetAssetGroup", "DeleteAssetGroup":
		req := &AssetGroupIDRequest{}
		if contractErr := decode(req); contractErr != nil {
			return nil, contractErr
		}
		if _, ok := LookupField(rawFields, "Id"); !ok {
			return nil, contractMissingParameter("Id")
		}
		id := deref(req.Id)
		if req.Id == nil || strings.TrimSpace(id) == "" {
			return nil, contractMissingParameter("GroupID")
		}
		return &ContractRequest{Action: action, Project: opts.Project, GroupID: id}, nil
	case "UpdateAssetGroup":
		req := &UpdateAssetGroupRequest{}
		if contractErr := decode(req); contractErr != nil {
			return nil, contractErr
		}
		if _, ok := LookupField(rawFields, "Id"); !ok {
			return nil, contractMissingParameter("Id")
		}
		id := deref(req.Id)
		if req.Id == nil || strings.TrimSpace(id) == "" {
			return nil, contractMissingParameter("GroupID")
		}
		if req.Name != nil && strings.TrimSpace(*req.Name) == "" {
			return nil, contractInvalidParameterMessage("Name", "Name cannot be empty string")
		}
		if req.Description != nil && utf8.RuneCountInString(*req.Description) > 300 {
			return nil, contractInvalidParameterMessage("Description", "Description too long")
		}
		return &ContractRequest{Action: action, Project: opts.Project, GroupID: id, UpdateGroup: req}, nil
	case "GetAsset", "DeleteAsset", "UpdateAsset":
		idOnly := &AssetGroupIDRequest{}
		if contractErr := decode(idOnly); contractErr != nil {
			return nil, contractErr
		}
		req := &UpdateAssetRequest{ProjectName: idOnly.ProjectName}
		if action == "UpdateAsset" {
			full := &UpdateAssetRequest{}
			if contractErr := decode(full); contractErr != nil {
				return nil, contractErr
			}
			req = full
		} else {
			req.Id = idOnly.Id
		}
		if _, ok := LookupField(rawFields, "Id"); !ok {
			return nil, contractMissingParameter("Id")
		}
		id := deref(req.Id)
		if idOnly.Id == nil || id == "" {
			return nil, contractMissingParameter("AssetID")
		}
		if !isValidAssetID(id) {
			return nil, contractInvalidParameterMessage("AssetID", "Id is Invalid")
		}
		if action == "UpdateAsset" {
			if req.Name != nil && utf8.RuneCountInString(*req.Name) > 64 {
				return nil, contractInvalidParameterMessage("Name", "Name must be no more than 64 characters")
			}
			return &ContractRequest{Action: action, Project: opts.Project, AssetID: id, UpdateAsset: req}, nil
		}
		return &ContractRequest{Action: action, Project: opts.Project, AssetID: id}, nil
	case "CreateAssetGroup":
		req := &CreateAssetGroupRequest{}
		if contractErr := decode(req); contractErr != nil {
			return nil, contractErr
		}
		if _, ok := LookupField(rawFields, "Name"); !ok || req.Name == nil || strings.TrimSpace(*req.Name) == "" {
			return nil, contractMissingParameter("Name")
		}
		if req.Description != nil && utf8.RuneCountInString(*req.Description) > 300 {
			return nil, contractInvalidParameterMessage("Description", "Description too long")
		}
		if req.GroupType != nil && *req.GroupType != "" {
			trimmedType := strings.TrimSpace(*req.GroupType)
			if trimmedType == "" || !groupTypeEnum[trimmedType] {
				return nil, contractInvalidParameter("GroupType")
			}
			if *req.GroupType != "AIGC" {
				return nil, contractInvalidParameterMessage("GroupType", "Only AIGC group type is supported")
			}
		}
		return &ContractRequest{Action: action, Project: opts.Project, CreateGroup: req}, nil
	case "CreateAsset":
		req := &CreateAssetRequest{}
		if contractErr := decode(req); contractErr != nil {
			return nil, contractErr
		}
		if _, ok := LookupField(rawFields, "GroupId"); !ok {
			return nil, contractMissingParameter("GroupId")
		}
		if _, ok := LookupField(rawFields, "URL"); !ok || req.URL == nil || *req.URL == "" {
			return nil, contractMissingParameter("URL")
		}
		if _, ok := LookupField(rawFields, "AssetType"); !ok || req.AssetType == nil || *req.AssetType == "" {
			return nil, contractMissingParameter("AssetType")
		}
		groupID := deref(req.GroupId)
		if req.GroupId == nil || groupID == "" {
			return nil, contractMissingParameter("GroupID")
		}
		if !isValidGroupID(groupID) {
			return nil, contractInvalidParameterMessage("GroupId", "GroupId format must be group-{timestamp}-{random}")
		}
		if !isValidAssetURL(*req.URL) {
			return nil, contractInvalidParameterMessage("URL", "URL must be a valid HTTP or HTTPS URL")
		}
		if !assetTypeEnum[*req.AssetType] {
			return nil, contractInvalidParameter("AssetType")
		}
		if req.Name != nil && utf8.RuneCountInString(*req.Name) > 64 {
			return nil, contractInvalidParameterMessage("Name", "Name must be no more than 64 characters")
		}
		return &ContractRequest{Action: action, Project: opts.Project, CreateAsset: req}, nil
	case "CreateVisualValidateSession":
		req := &VisualSessionRequest{}
		if contractErr := decode(req); contractErr != nil {
			return nil, contractErr
		}
		if _, ok := LookupField(rawFields, "CallbackURL"); !ok || req.CallbackURL == nil || strings.TrimSpace(*req.CallbackURL) == "" {
			return nil, contractMissingParameter("CallbackURL")
		}
		parsed, err := url.ParseRequestURI(*req.CallbackURL)
		if err != nil {
			return nil, contractInvalidParameterMessage("CallbackURL", "CallbackURL must be a valid URL")
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return nil, contractInvalidParameterMessage("CallbackURL", "CallbackURL scheme must be http or https")
		}
		return &ContractRequest{Action: action, Project: opts.Project, VisualSession: req}, nil
	case "GetVisualValidateResult":
		req := &VisualResultRequest{}
		if contractErr := decode(req); contractErr != nil {
			return nil, contractErr
		}
		if _, ok := LookupField(rawFields, "BytedToken"); !ok {
			return nil, contractMissingParameter("BytedToken")
		}
		return &ContractRequest{Action: action, Project: opts.Project, VisualToken: deref(req.BytedToken), VisualResult: req}, nil
	default:
		return nil, contractInvalidAction()
	}
}

func decodeError(err error) *ContractError {
	switch typed := err.(type) {
	case *json.UnmarshalTypeError:
		if typed.Field == "" {
			return contractBodyFormat()
		}
		return contractInvalidParameter(typed.Field)
	case *json.SyntaxError:
		return contractBodyFormat()
	default:
		return contractBodyFormat()
	}
}

func validateGroupsList(req *GroupsListRequest, rawFields []Field, opts ContractOptions) (*ContractRequest, *ContractError) {
	rawFilter, hasFilter := LookupField(rawFields, "Filter")
	if !hasFilter {
		return nil, contractMissingParameter("Filter")
	}
	filterFields, filterIsObject := objectFields(rawFilter)
	if !filterIsObject {
		// A present but non-object Filter already failed the typed decode;
		// a null Filter decodes to nil and reaches this branch as "no GroupType".
		filterFields = nil
	}
	if _, ok := LookupField(filterFields, "GroupType"); !ok {
		return nil, contractMissingParameter("Filter.GroupType")
	}
	if req.Filter == nil || req.Filter.GroupType == nil {
		return nil, contractMissingParameter("Filter.GroupType")
	}
	groupType := strings.TrimSpace(*req.Filter.GroupType)
	if groupType == "" {
		return nil, contractMissingParameter("GroupType")
	}
	if !groupTypeEnum[groupType] {
		return nil, contractInvalidParameter("GroupType")
	}
	req.Filter.GroupType = &groupType
	if contractErr := validateListCommon(
		req.SortBy, req.SortOrder, req.NextToken, req.MaxResults, req.PageNumber, req.PageSize,
		groupSortBy, groupPageWindowMax, "AssetGroup", groupDocID,
	); contractErr != nil {
		return nil, contractErr
	}
	return &ContractRequest{Action: "ListAssetGroups", Project: opts.Project, GroupsList: req}, nil
}

func validateAssetsList(req *AssetsListRequest, rawFields []Field, opts ContractOptions) (*ContractRequest, *ContractError) {
	rawFilter, hasFilter := LookupField(rawFields, "Filter")
	if !hasFilter {
		return nil, contractMissingParameter("Filter")
	}
	filterFields, filterIsObject := objectFields(rawFilter)
	if !filterIsObject {
		filterFields = nil
	}
	if _, ok := LookupField(filterFields, "GroupType"); !ok {
		return nil, contractMissingParameter("Filter.GroupType")
	}
	if req.Filter == nil || req.Filter.GroupType == nil || *req.Filter.GroupType == "" {
		return nil, contractMissingParameter("Filter.GroupType")
	}
	groupType := strings.TrimSpace(*req.Filter.GroupType)
	if groupType == "" || !groupTypeEnum[groupType] {
		return nil, contractInvalidParameter("Filter.GroupType")
	}
	if contractErr := validateListCommon(
		req.SortBy, req.SortOrder, req.NextToken, req.MaxResults, req.PageNumber, req.PageSize,
		assetSortBy, assetPageWindowMax, "Asset", assetDocID,
	); contractErr != nil {
		return nil, contractErr
	}
	return &ContractRequest{Action: "ListAssets", Project: opts.Project, AssetsList: req}, nil
}

// validateListCommon applies the official ordering of list parameter checks:
// type errors already surfaced during decode; then SortBy, SortOrder,
// empty NextToken, NextToken mixed with paging, MaxResults mixed with paging,
// MaxResults range, PageNumber range, PageSize range, and the page window.
func validateListCommon(sortBy, sortOrder, nextToken *string, maxResults *int32, pageNumber, pageSize *int64,
	sortByEnum map[string]bool, windowMax int64, resourceType, docID string) *ContractError {
	if sortBy != nil && *sortBy != "" && !sortByEnum[*sortBy] {
		return contractInvalidParameter("SortBy")
	}
	if sortOrder != nil && *sortOrder != "" && !sortOrderEnum[*sortOrder] {
		return contractInvalidParameter("SortOrder")
	}
	hasPage := pageNumber != nil || pageSize != nil
	if nextToken != nil {
		if *nextToken == "" {
			return contractInvalidParameterMessage("NextToken", "NextToken must not be empty.")
		}
		if hasPage {
			return contractInvalidParameterMessage("NextToken", "NextToken cannot be used together with PageNumber or PageSize.")
		}
	}
	if maxResults != nil {
		if hasPage {
			return contractInvalidParameterMessage("MaxResults", "MaxResults cannot be used together with PageNumber or PageSize.")
		}
		if *maxResults < 1 || *maxResults > 100 {
			return contractInvalidParameterMessage("MaxResults", "MaxResults must be between 1 and 100")
		}
	}
	if pageNumber != nil && *pageNumber < 1 {
		return contractInvalidParameterMessage("PageNumber", "PageNumber must be greater than 0")
	}
	if pageSize != nil {
		if *pageSize < 1 {
			return contractInvalidParameterMessage("PageSize", "PageSize must be greater than 0")
		}
		if *pageSize > 100 {
			return contractInvalidParameterMessage("PageSize", "PageSize must not exceed 100")
		}
	}
	if hasPage {
		effectiveNumber := int64(1)
		if pageNumber != nil {
			effectiveNumber = *pageNumber
		}
		effectiveSize := int64(10)
		if pageSize != nil {
			effectiveSize = *pageSize
		}
		if effectiveNumber*effectiveSize > windowMax {
			return contractLimitExceeded(windowMax, resourceType, docID, effectiveNumber, effectiveSize)
		}
	}
	return nil
}

func objectFields(raw json.RawMessage) ([]Field, bool) {
	if isJSONNull(raw) {
		return nil, false
	}
	fields, err := ParseObject(raw)
	if err != nil {
		return nil, false
	}
	return fields, true
}

func isValidGroupID(id string) bool {
	parts := strings.Split(id, "-")
	if len(parts) != 3 || parts[0] != "group" {
		return false
	}
	for _, digit := range parts[1] {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	if len(parts[1]) == 0 || len(parts[2]) == 0 {
		return false
	}
	for _, char := range parts[2] {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func isValidAssetID(id string) bool {
	parts := strings.Split(id, "-")
	if len(parts) != 3 || parts[0] != "asset" {
		return false
	}
	for _, digit := range parts[1] {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	if len(parts[1]) == 0 || len(parts[2]) == 0 {
		return false
	}
	for _, char := range parts[2] {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func isValidAssetURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	return parsed.Hostname() != ""
}

// scanProjectName reproduces the official IAM pre-check on the raw body: it
// leniently reads every top-level key matching ProjectName case-insensitively
// (even from bodies that are not valid JSON) and denies values other than the
// channel project, the empty string, or the official default. Every
// case-variant occurrence must be allowed, which closes the duplicate-key
// smuggling vector; the canonical forward body drops them all.
func scanProjectName(body []byte, channelProject string) *string {
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	token, err := decoder.Token()
	if err != nil {
		return nil
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			// Lenient like the official IAM layer: keep what was read so far.
			return nil
		}
		if !strings.EqualFold(key, "ProjectName") || isJSONNull(value) {
			continue
		}
		var text string
		if err := json.Unmarshal(value, &text); err == nil {
			if text == "" || text == "default" || text == channelProject {
				continue
			}
			return &text
		}
		literal := string(bytesCompact(value))
		return &literal
	}
	return nil
}

func bytesCompact(raw json.RawMessage) []byte {
	compact := make([]byte, 0, len(raw))
	for _, char := range []byte(string(raw)) {
		if char == ' ' || char == '\n' || char == '\r' || char == '\t' {
			continue
		}
		compact = append(compact, char)
	}
	return compact
}
