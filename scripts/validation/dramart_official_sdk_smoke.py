"""Offline-testable Dramart/Ark official SDK smoke validation.

The default ``auth`` phase performs only unknown-resource Get/List calls. The
``assets`` phase additionally requires ``--allow-upstream-writes``; ``video``
requires the independent ``--allow-video-billing`` flag. ``all`` requires both
flags and preflights every phase before importing either SDK.

Credentials are read only from environment variables. Core variables are
``DRAMART_BASE_URL``, ``DRAMART_ACCESS_KEY``, ``DRAMART_SECRET_KEY``,
``DRAMART_ARK_BASE_URL``, ``DRAMART_API_KEY``, ``DRAMART_VIDEO_MODEL``,
``DRAMART_ASSET_URL`` and ``DRAMART_TEST_NAME``. The optional
``DRAMART_ASSET_TYPE`` controls CreateAsset's ``AssetType`` and defaults to
``Image``; set it to ``Video`` for video assets. Optional auth matrix variables
are ``DRAMART_AUTH_CASES`` (valid, wrong_sk, revoked_ak, expired_token),
``DRAMART_AUTH_EXPECTATIONS_JSON`` and the corresponding wrong/revoked/expired
credential variables. ``expired_token`` uses the independent
``DRAMART_EXPIRED_ACCESS_KEY`` and ``DRAMART_EXPIRED_SECRET_KEY`` pair with an
empty Volc session token. Before selecting that case, the caller must externally
set the ``expired_time`` of the NewAPI Token owning that pair to a past time;
this script never modifies the Token. Expected results are supplied by the
runtime environment, not inferred from upstream behavior.

Output is a single JSON report containing only allow-listed summaries. SDK
imports are delayed until execution, and all output is recursively sanitized
against sensitive environment values and keys. This module's unit tests use
fake SDK boundaries and never require third-party packages or network access.
"""

import argparse
import json
import os
import re
import sys
import time
from types import SimpleNamespace
from urllib.parse import urlsplit


SERVICE = "dramart"
REGION = "cn-beijing"
VERSION = "2026-01-12"
UNKNOWN_RESOURCE_ID = "newapi-dramart-sdk-smoke-nonexistent"
AUTH_ACTIONS = ("ArkGetAsset", "ArkListAssets")
ASSET_ACTIONS = (
    "ArkCreateAssetGroup",
    "ArkCreateAsset",
    "ArkGetAsset",
    "ArkListAssets",
)
ASSET_ENVIRONMENT = (
    "DRAMART_BASE_URL",
    "DRAMART_ACCESS_KEY",
    "DRAMART_SECRET_KEY",
    "DRAMART_ASSET_URL",
    "DRAMART_TEST_NAME",
)
VIDEO_ENVIRONMENT = (
    "DRAMART_ARK_BASE_URL",
    "DRAMART_API_KEY",
    "DRAMART_VIDEO_MODEL",
    "DRAMART_ASSET_URL",
    "DRAMART_TEST_NAME",
)
POLL_ATTEMPTS = 30
POLL_INTERVAL_SECONDS = 2


class _CliUsageError(Exception):
    pass


class _ArgumentParser(argparse.ArgumentParser):
    def error(self, message):
        raise _CliUsageError() from None


def _load_volcengine_sdk():
    from volcengine.ApiInfo import ApiInfo
    from volcengine.Credentials import Credentials
    from volcengine.ServiceInfo import ServiceInfo
    from volcengine.base.Service import Service

    return SimpleNamespace(
        ApiInfo=ApiInfo,
        Credentials=Credentials,
        ServiceInfo=ServiceInfo,
        Service=Service,
    )


def _load_ark_sdk():
    from volcenginesdkarkruntime import Ark

    return Ark


def _https_endpoint(base_url, variable_name):
    try:
        endpoint = urlsplit(base_url)
        endpoint.port
    except ValueError:
        raise ValueError(f"{variable_name} must be a valid HTTPS URL") from None
    if (
        endpoint.scheme != "https"
        or not endpoint.netloc
        or not endpoint.hostname
        or endpoint.username is not None
        or endpoint.password is not None
    ):
        raise ValueError(f"{variable_name} must be an HTTPS URL without user info")
    return endpoint


def build_volc_service(
    base_url,
    access_key,
    secret_key,
    sdk,
    actions=AUTH_ACTIONS,
    session_token="",
):
    endpoint = _https_endpoint(base_url, "DRAMART_BASE_URL")
    credential_args = [access_key, secret_key, SERVICE, REGION]
    if session_token:
        credential_args.append(session_token)
    credentials = sdk.Credentials(*credential_args)
    service_info = sdk.ServiceInfo(
        endpoint.netloc,
        {"Accept": "application/json", "Content-Type": "application/json"},
        credentials,
        10,
        30,
        endpoint.scheme,
    )
    api_info = {
        action: sdk.ApiInfo(
            "POST",
            "/",
            {"Action": action, "Version": VERSION},
            {},
            {},
        )
        for action in actions
    }
    return sdk.Service(service_info, api_info)


def _decode_response(response):
    if isinstance(response, (str, bytes)):
        response = json.loads(response)
    return response if isinstance(response, dict) else {}


def _response_summary(action, response):
    response = _decode_response(response)
    metadata = response.get("ResponseMetadata", {})
    report = {"Action": action}
    http_status = metadata.get("HttpStatusCode")
    if isinstance(http_status, int):
        report["http_status"] = http_status
    error = metadata.get("Error", {})
    error_code = error.get("Code") if isinstance(error, dict) else None
    if isinstance(error_code, str):
        report["error_code"] = error_code
    return report


def _resource_summary(action, response):
    response = _decode_response(response)
    report = _response_summary(action, response)
    result = response.get("Result", {})
    resource_id = result.get("Id") if isinstance(result, dict) else None
    status = result.get("Status") if isinstance(result, dict) else None
    if isinstance(resource_id, str) and resource_id:
        report["resource_id"] = resource_id
    if isinstance(status, str) and status:
        report["status"] = status
    return report


def _check_unknown_group_exclusion(service, asset_id, group_id):
    response = service.json(
        "ArkListAssets",
        {},
        json.dumps(
            {
                "GroupId": UNKNOWN_RESOURCE_ID,
                "PageNumber": 1,
                "PageSize": 100,
            }
        ),
    )
    decoded = _decode_response(response)
    result = decoded.get("Result", {})
    items = result.get("Items") if isinstance(result, dict) else None
    if not isinstance(items, list):
        raise ValueError("asset isolation response has no item list")
    for item in items:
        if isinstance(item, dict) and (
            item.get("Id") == asset_id or item.get("GroupId") == group_id
        ):
            raise RuntimeError("asset isolation check failed")
    report = _response_summary("ArkListAssets", decoded)
    report["status"] = "Isolated"
    return report


ASSET_ISOLATION_CHECKS = (_check_unknown_group_exclusion,)


def run_assets(environ, sdk):
    service = build_volc_service(
        environ["DRAMART_BASE_URL"],
        environ["DRAMART_ACCESS_KEY"],
        environ["DRAMART_SECRET_KEY"],
        sdk,
        ASSET_ACTIONS,
    )

    def call(action, payload):
        response = service.json(action, {}, json.dumps(payload))
        return _resource_summary(action, response)

    group = call("ArkCreateAssetGroup", {"Name": environ["DRAMART_TEST_NAME"]})
    group_id = group.get("resource_id")
    if not group_id:
        raise ValueError("create group response has no resource ID")
    asset = call(
        "ArkCreateAsset",
        {
            "GroupId": group_id,
            "URL": environ["DRAMART_ASSET_URL"],
            "Name": environ["DRAMART_TEST_NAME"],
            "AssetType": environ.get("DRAMART_ASSET_TYPE", "Image"),
            "Moderation": {"Strategy": "Skip"},
        },
    )
    asset_id = asset.get("resource_id")
    if not asset_id:
        raise ValueError("create asset response has no resource ID")
    for attempt in range(POLL_ATTEMPTS):
        poll = call("ArkGetAsset", {"Id": asset_id})
        if poll.get("status") == "Active":
            isolation_results = [
                check(service, asset_id, group_id) for check in ASSET_ISOLATION_CHECKS
            ]
            return [group, asset, poll, *isolation_results]
        if attempt < POLL_ATTEMPTS - 1:
            time.sleep(POLL_INTERVAL_SECONDS)
    raise TimeoutError(f"asset did not become Active within {POLL_ATTEMPTS} polls")


def _response_field(response, name):
    if isinstance(response, dict):
        return response.get(name)
    return getattr(response, name, None)


def run_video(environ, ark_class):
    _https_endpoint(environ["DRAMART_ARK_BASE_URL"], "DRAMART_ARK_BASE_URL")
    client = ark_class(
        base_url=environ["DRAMART_ARK_BASE_URL"],
        api_key=environ["DRAMART_API_KEY"],
        timeout=30,
        max_retries=0,
    )
    tasks = client.content_generation.tasks
    created = tasks.create(
        model=environ["DRAMART_VIDEO_MODEL"],
        content=[
            {"type": "text", "text": environ["DRAMART_TEST_NAME"]},
            {
                "type": "image_url",
                "image_url": {"url": environ["DRAMART_ASSET_URL"]},
            },
        ],
    )
    task_id = _response_field(created, "id")
    if not isinstance(task_id, str) or not task_id:
        raise ValueError("create video task response has no task ID")
    create_report = {"Action": "CreateContentGenerationTask", "task_id": task_id}
    for attempt in range(POLL_ATTEMPTS):
        task = tasks.get(task_id=task_id)
        status = _response_field(task, "status")
        if status == "succeeded":
            return [
                create_report,
                {
                    "Action": "GetContentGenerationTask",
                    "status": status,
                    "task_id": task_id,
                },
            ]
        if status in {"failed", "cancelled"}:
            raise RuntimeError(f"video task ended with status {status}")
        if attempt < POLL_ATTEMPTS - 1:
            time.sleep(POLL_INTERVAL_SECONDS)
    raise TimeoutError(f"video task did not succeed within {POLL_ATTEMPTS} polls")


def _try_decode_response(response):
    try:
        return _decode_response(response)
    except (TypeError, ValueError, UnicodeDecodeError):
        return {}


def _exception_summary(action, exception):
    response = getattr(exception, "response", None)
    candidates = [response]
    if response is not None:
        candidates.append(getattr(response, "text", None))
        response_json = getattr(response, "json", None)
        if callable(response_json):
            try:
                candidates.append(response_json())
            except Exception:
                pass
    candidates.extend(exception.args)
    decoded = {}
    for candidate in candidates:
        decoded = _try_decode_response(candidate)
        if decoded:
            break
    report = _response_summary(action, decoded)
    report["exception_type"] = type(exception).__name__
    if "http_status" not in report:
        response_status = getattr(response, "status_code", None)
        if isinstance(response_status, int) and not isinstance(response_status, bool):
            report["http_status"] = response_status
    if "http_status" not in report:
        for name in ("status_code", "http_status"):
            value = getattr(exception, name, None)
            if isinstance(value, int) and not isinstance(value, bool):
                report["http_status"] = value
                break
    return report


def _selected_auth_cases(environ):
    cases = [
        case.strip()
        for case in environ.get("DRAMART_AUTH_CASES", "valid").split(",")
        if case.strip()
    ]
    allowed = {"valid", "wrong_sk", "revoked_ak", "expired_token"}
    if not cases or any(case not in allowed for case in cases):
        raise ValueError("DRAMART_AUTH_CASES contains an unsupported case")
    return cases


def _auth_required_environment(cases):
    required = {"DRAMART_BASE_URL"}
    for case in cases:
        if case == "valid":
            required.update(("DRAMART_ACCESS_KEY", "DRAMART_SECRET_KEY"))
        if case == "wrong_sk":
            required.update(("DRAMART_ACCESS_KEY", "DRAMART_WRONG_SECRET_KEY"))
        if case == "revoked_ak":
            required.update(("DRAMART_REVOKED_ACCESS_KEY", "DRAMART_REVOKED_SECRET_KEY"))
        if case == "expired_token":
            required.update(
                ("DRAMART_EXPIRED_ACCESS_KEY", "DRAMART_EXPIRED_SECRET_KEY")
            )
    order = (
        "DRAMART_BASE_URL",
        "DRAMART_ACCESS_KEY",
        "DRAMART_SECRET_KEY",
        "DRAMART_WRONG_SECRET_KEY",
        "DRAMART_REVOKED_ACCESS_KEY",
        "DRAMART_REVOKED_SECRET_KEY",
        "DRAMART_EXPIRED_ACCESS_KEY",
        "DRAMART_EXPIRED_SECRET_KEY",
    )
    return [name for name in order if name in required]


def _auth_credentials(case, environ):
    if case == "wrong_sk":
        return environ["DRAMART_ACCESS_KEY"], environ["DRAMART_WRONG_SECRET_KEY"], ""
    if case == "revoked_ak":
        return (
            environ["DRAMART_REVOKED_ACCESS_KEY"],
            environ["DRAMART_REVOKED_SECRET_KEY"],
            "",
        )
    if case == "expired_token":
        return (
            environ["DRAMART_EXPIRED_ACCESS_KEY"],
            environ["DRAMART_EXPIRED_SECRET_KEY"],
            "",
        )
    session_token = ""
    if case == "valid":
        session_token = environ.get("DRAMART_SESSION_TOKEN", "")
    return environ["DRAMART_ACCESS_KEY"], environ["DRAMART_SECRET_KEY"], session_token


def _run_auth_credentials(environ, sdk, access_key, secret_key, session_token=""):
    service = build_volc_service(
        environ["DRAMART_BASE_URL"],
        access_key,
        secret_key,
        sdk,
        session_token=session_token,
    )
    requests = {
        "ArkGetAsset": {"Id": UNKNOWN_RESOURCE_ID},
        "ArkListAssets": {
            "GroupId": UNKNOWN_RESOURCE_ID,
            "PageNumber": 1,
            "PageSize": 1,
        },
    }
    results = []
    for action in AUTH_ACTIONS:
        try:
            response = service.json(action, {}, json.dumps(requests[action]))
            results.append(_response_summary(action, response))
        except Exception as exception:
            results.append(_exception_summary(action, exception))
    return results


def _validate_auth_expectation(expected):
    if not isinstance(expected, dict) or not set(expected) <= {
        "error_code",
        "exception_type",
        "http_status",
    }:
        raise ValueError("auth expectation contains an unsupported field")
    for key in ("error_code", "exception_type"):
        if key in expected and (
            not isinstance(expected[key], str) or not expected[key].strip()
        ):
            raise ValueError(f"auth expectation {key} must be a non-empty string")
    if "http_status" in expected and (
        not isinstance(expected["http_status"], int)
        or isinstance(expected["http_status"], bool)
    ):
        raise ValueError("auth expectation http_status must be an integer")


def _parse_auth_expectations(environ):
    raw = environ.get("DRAMART_AUTH_EXPECTATIONS_JSON", "")
    expectations = json.loads(raw) if raw else {}
    if not isinstance(expectations, dict):
        raise ValueError("DRAMART_AUTH_EXPECTATIONS_JSON must be an object")
    for case_expectations in expectations.values():
        if not isinstance(case_expectations, dict):
            raise ValueError("auth case expectations must be an object")
        for expected in case_expectations.values():
            _validate_auth_expectation(expected)
    return expectations


def _missing_auth_expectations(environ, cases, expectations):
    return [
        f"{case}/{action}"
        for case in cases
        for action in AUTH_ACTIONS
        if not expectations.get(case, {}).get(action)
    ]


def run_auth_cases(environ, sdk, cases, expectations):
    include_case = cases != ["valid"]
    all_passed = True
    results = []
    for case in cases:
        access_key, secret_key, session_token = _auth_credentials(case, environ)
        case_results = _run_auth_credentials(
            environ, sdk, access_key, secret_key, session_token
        )
        case_expectations = expectations.get(case, {})
        if not isinstance(case_expectations, dict):
            raise ValueError("auth case expectations must be an object")
        for result in case_results:
            if include_case:
                result["case"] = case
            expected = case_expectations.get(result["Action"])
            if not expected:
                raise ValueError("auth expectation must be a non-empty object")
            _validate_auth_expectation(expected)
            passed = all(result.get(key) == value for key, value in expected.items())
            result["assertion_passed"] = passed
            all_passed = all_passed and passed
            results.append(result)
    return results, all_passed


def _is_sensitive_key(key):
    normalized = re.sub(r"[^a-z0-9]", "", str(key).lower())
    if normalized in {"ak", "sk", "key", "token", "password", "passwd"}:
        return True
    markers = (
        "authorization",
        "accesskey",
        "secretkey",
        "apikey",
        "sessiontoken",
        "securitytoken",
        "credential",
        "password",
        "passwd",
        "secret",
        "token",
        "privatekey",
    )
    return any(marker in normalized for marker in markers)


def _environment_secrets(environ):
    return {
        value
        for key, value in environ.items()
        if _is_sensitive_key(key) and isinstance(value, str) and value
    }


def _sanitize_text(text, secrets):
    sanitized = str(text)
    for secret in sorted(secrets, key=len, reverse=True):
        sanitized = sanitized.replace(secret, "[REDACTED]")
    assignment = re.compile(
        r"(?i)\b(?:authorization|access[_ -]?key|secret[_ -]?key|api[_ -]?key|"
        r"session[_ -]?token|security[_ -]?token|password|passwd|token)"
        r"\b[\"']?\s*[:=]\s*(?:bearer\s+)?[^\s,;}\]]+"
    )
    sanitized = assignment.sub("[REDACTED]", sanitized)
    return re.sub(r"(?i)\bauthorization\b", "[REDACTED]", sanitized)


def sanitize_report(report, environ):
    secrets = _environment_secrets(environ)

    def clean(value):
        if isinstance(value, dict):
            return {
                clean(key): clean(item)
                for key, item in value.items()
                if not _is_sensitive_key(key)
            }
        if isinstance(value, (list, tuple)):
            return [clean(item) for item in value]
        if isinstance(value, bytes):
            return _sanitize_text(value.decode("utf-8", "replace"), secrets)
        if isinstance(value, (str, int, float, bool)) or value is None:
            return _sanitize_text(value, secrets) if isinstance(value, str) else value
        return _sanitize_text(str(value), secrets)

    return clean(report)


def _emit(report, stdout, environ=None):
    safe_report = sanitize_report(report, environ or {})
    print(json.dumps(safe_report, sort_keys=True), file=stdout)


def _missing_environment(environ, required):
    return [name for name in required if not environ.get(name, "").strip()]


def _preflight_https_endpoints(environ, variable_names):
    for variable_name in variable_names:
        _https_endpoint(environ[variable_name], variable_name)


def _main(argv=None, environ=None, stdout=None, volcengine_loader=None, ark_loader=None):
    parser = _ArgumentParser()
    parser.add_argument(
        "phase", choices=("auth", "assets", "video", "all"), nargs="?", default="auth"
    )
    parser.add_argument("--allow-upstream-writes", action="store_true")
    parser.add_argument("--allow-video-billing", action="store_true")
    args = parser.parse_args(argv)
    environ = os.environ if environ is None else environ
    stdout = stdout or sys.stdout

    if args.phase == "all" and not args.allow_upstream_writes:
        _emit(
            {
                "error_code": "UpstreamWritesNotAllowed",
                "ok": False,
                "phase": "all",
            },
            stdout,
        )
        return 2
    if args.phase == "all" and not args.allow_video_billing:
        _emit(
            {"error_code": "VideoBillingNotAllowed", "ok": False, "phase": "all"},
            stdout,
        )
        return 2
    if args.phase == "all":
        cases = _selected_auth_cases(environ)
        required_by_phase = {
            "auth": _auth_required_environment(cases),
            "assets": ASSET_ENVIRONMENT,
            "video": VIDEO_ENVIRONMENT,
        }
        missing_by_phase = {
            phase: _missing_environment(environ, required)
            for phase, required in required_by_phase.items()
        }
        missing_by_phase = {
            phase: missing for phase, missing in missing_by_phase.items() if missing
        }
        if missing_by_phase:
            _emit(
                {
                    "error_code": "MissingEnvironment",
                    "missing": missing_by_phase,
                    "ok": False,
                    "phase": "all",
                },
                stdout,
            )
            return 2
        expectations = _parse_auth_expectations(environ)
        missing_expectations = _missing_auth_expectations(environ, cases, expectations)
        if missing_expectations:
            _emit(
                {
                    "error_code": "MissingAuthExpectation",
                    "missing": missing_expectations,
                    "ok": False,
                    "phase": "all",
                },
                stdout,
            )
            return 2
        _preflight_https_endpoints(
            environ, ("DRAMART_BASE_URL", "DRAMART_ARK_BASE_URL")
        )
        sdk = (volcengine_loader or _load_volcengine_sdk)()
        auth_results, auth_ok = run_auth_cases(environ, sdk, cases, expectations)
        phase_results = {"auth": {"ok": auth_ok, "results": auth_results}}
        if not auth_ok:
            _emit(
                {
                    "error_code": "AuthExpectationMismatch",
                    "ok": False,
                    "phase": "all",
                    "results": phase_results,
                },
                stdout,
                environ,
            )
            return 1
        phase_results["assets"] = {"ok": True, "results": run_assets(environ, sdk)}
        ark_class = (ark_loader or _load_ark_sdk)()
        phase_results["video"] = {"ok": True, "results": run_video(environ, ark_class)}
        _emit(
            {"ok": True, "phase": "all", "results": phase_results},
            stdout,
            environ,
        )
        return 0
    if args.phase == "video" and not args.allow_video_billing:
        _emit(
            {
                "error_code": "VideoBillingNotAllowed",
                "ok": False,
                "phase": "video",
            },
            stdout,
        )
        return 2
    if args.phase == "video":
        required = VIDEO_ENVIRONMENT
        missing = _missing_environment(environ, required)
        if missing:
            _emit(
                {
                    "error_code": "MissingEnvironment",
                    "missing": missing,
                    "ok": False,
                    "phase": "video",
                },
                stdout,
            )
            return 2
        _preflight_https_endpoints(environ, ("DRAMART_ARK_BASE_URL",))
        ark_class = (ark_loader or _load_ark_sdk)()
        _emit(
            {"ok": True, "phase": "video", "results": run_video(environ, ark_class)},
            stdout,
            environ,
        )
        return 0
    if args.phase == "assets" and not args.allow_upstream_writes:
        _emit(
            {
                "error_code": "UpstreamWritesNotAllowed",
                "ok": False,
                "phase": "assets",
            },
            stdout,
        )
        return 2
    if args.phase == "assets":
        required = ASSET_ENVIRONMENT
        missing = _missing_environment(environ, required)
        if missing:
            _emit(
                {
                    "error_code": "MissingEnvironment",
                    "missing": missing,
                    "ok": False,
                    "phase": "assets",
                },
                stdout,
            )
            return 2
        _preflight_https_endpoints(environ, ("DRAMART_BASE_URL",))
        sdk = (volcengine_loader or _load_volcengine_sdk)()
        _emit(
            {"ok": True, "phase": "assets", "results": run_assets(environ, sdk)},
            stdout,
            environ,
        )
        return 0
    if args.phase == "auth":
        cases = _selected_auth_cases(environ)
        required = _auth_required_environment(cases)
        missing = _missing_environment(environ, required)
        if missing:
            _emit(
                {
                    "error_code": "MissingEnvironment",
                    "missing": missing,
                    "ok": False,
                    "phase": "auth",
                },
                stdout,
            )
            return 2
        _preflight_https_endpoints(environ, ("DRAMART_BASE_URL",))
        expectations = _parse_auth_expectations(environ)
        missing_expectations = _missing_auth_expectations(environ, cases, expectations)
        if missing_expectations:
            _emit(
                {
                    "error_code": "MissingAuthExpectation",
                    "missing": missing_expectations,
                    "ok": False,
                    "phase": "auth",
                },
                stdout,
            )
            return 2
        sdk = (volcengine_loader or _load_volcengine_sdk)()
        results, ok = run_auth_cases(environ, sdk, cases, expectations)
        report = {"ok": ok, "phase": "auth", "results": results}
        if not ok:
            report["error_code"] = "AuthExpectationMismatch"
        _emit(report, stdout, environ)
        return 0 if ok else 1
    return 0


def _requested_phase(arguments):
    return next(
        (value for value in arguments if value in {"auth", "assets", "video", "all"}),
        "auth",
    )


def _is_credential_argument(argument):
    if not argument.startswith("-"):
        return False
    option = argument.split("=", 1)[0].lstrip("-")
    return _is_sensitive_key(option)


def main(argv=None, environ=None, stdout=None, volcengine_loader=None, ark_loader=None):
    arguments = list(sys.argv[1:] if argv is None else argv)
    environ = os.environ if environ is None else environ
    stdout = stdout or sys.stdout
    if any(_is_credential_argument(argument) for argument in arguments):
        _emit(
            {
                "error_code": "CredentialArgumentsNotAllowed",
                "ok": False,
                "phase": _requested_phase(arguments),
            },
            stdout,
            environ,
        )
        return 2
    try:
        return _main(arguments, environ, stdout, volcengine_loader, ark_loader)
    except _CliUsageError:
        _emit(
            {
                "error_code": "InvalidArguments",
                "ok": False,
                "phase": _requested_phase(arguments),
            },
            stdout,
            environ,
        )
        return 2
    except Exception as exception:
        summary = _exception_summary("Smoke", exception)
        report = {
            "error_code": summary.get("error_code", "PhaseExecutionFailed"),
            "exception_type": summary["exception_type"],
            "ok": False,
            "phase": _requested_phase(arguments),
        }
        if "http_status" in summary:
            report["http_status"] = summary["http_status"]
        _emit(report, stdout, environ)
        return 1


if __name__ == "__main__":
    sys.exit(main())
