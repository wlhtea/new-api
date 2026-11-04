import io
import json
import os
import subprocess
import sys
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import dramart_official_sdk_smoke as smoke


class FakeCredentials:
    def __init__(self, *args):
        self.args = args


class FakeServiceInfo:
    def __init__(self, host, headers, credentials, connect_timeout, socket_timeout, scheme):
        self.host = host
        self.headers = headers
        self.credentials = credentials
        self.connect_timeout = connect_timeout
        self.socket_timeout = socket_timeout
        self.scheme = scheme


class FakeApiInfo:
    def __init__(self, method, path, query, group, info):
        self.method = method
        self.path = path
        self.query = query
        self.group = group
        self.info = info


class FakeService:
    def __init__(self, service_info, api_info):
        type(self).last_instance = self
        self.service_info = service_info
        self.api_info = api_info
        self.calls = []


def fake_volcengine_sdk(service_class=FakeService):
    return SimpleNamespace(
        ApiInfo=FakeApiInfo,
        Credentials=FakeCredentials,
        ServiceInfo=FakeServiceInfo,
        Service=service_class,
    )


class ServiceContractTests(unittest.TestCase):
    def test_service_info_uses_https_netloc_and_dramart_contract(self):
        sdk = fake_volcengine_sdk()
        build = getattr(smoke, "build_volc_service", None)
        self.assertIsNotNone(build, "Service builder is missing")

        service = build(
            "https://dramart.example.test:8443",
            "unit-ak",
            "unit-sk",
            sdk,
        )

        self.assertEqual("dramart.example.test:8443", service.service_info.host)
        self.assertEqual("https", service.service_info.scheme)
        self.assertEqual(
            ("unit-ak", "unit-sk", "dramart", "cn-beijing"),
            service.service_info.credentials.args,
        )
        self.assertEqual({"ArkGetAsset", "ArkListAssets"}, set(service.api_info))
        for action, api in service.api_info.items():
            self.assertEqual("POST", api.method)
            self.assertEqual("/", api.path)
            self.assertEqual(
                {"Action": action, "Version": "2026-01-12"},
                api.query,
            )
    def test_service_builder_rejects_non_https_or_hostless_urls(self):
        for url in (
            "http://dramart.example.test",
            "https:///missing-host",
            "https://unit-ak:unit-sk@dramart.example.test",
        ):
            with self.subTest(url=url):
                with self.assertRaisesRegex(ValueError, "HTTPS URL"):
                    smoke.build_volc_service(url, "unit-ak", "unit-sk", fake_volcengine_sdk())


class AuthTests(unittest.TestCase):
    def test_auth_uses_unknown_resource_get_and_list_with_safe_results(self):
        class AuthService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                responses = {
                    "ArkGetAsset": json.dumps(
                        {
                            "ResponseMetadata": {
                                "HttpStatusCode": 404,
                                "Error": {"Code": "ResourceNotFound"},
                            },
                            "Result": {"Id": "upstream-id-must-not-be-copied"},
                        }
                    ),
                    "ArkListAssets": {
                        "ResponseMetadata": {"HttpStatusCode": 200},
                        "Result": {"Items": [{"Id": "also-not-copied"}]},
                    },
                }
                return responses[action]

        sdk = fake_volcengine_sdk(AuthService)
        stdout = io.StringIO()
        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "unit-ak",
                "DRAMART_SECRET_KEY": "unit-sk",
                "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(
                    {
                        "valid": {
                            "ArkGetAsset": {
                                "error_code": "ResourceNotFound",
                                "http_status": 404,
                            },
                            "ArkListAssets": {"http_status": 200},
                        }
                    }
                ),
            },
            stdout=stdout,
            volcengine_loader=lambda: sdk,
        )

        self.assertEqual(0, result)
        self.assertTrue(stdout.getvalue(), "auth did not emit a report")
        report = json.loads(stdout.getvalue())
        service = sdk.Service.last_instance
        self.assertEqual(
            [
                ("ArkGetAsset", {}, {"Id": smoke.UNKNOWN_RESOURCE_ID}),
                (
                    "ArkListAssets",
                    {},
                    {
                        "GroupId": smoke.UNKNOWN_RESOURCE_ID,
                        "PageNumber": 1,
                        "PageSize": 1,
                    },
                ),
            ],
            service.calls,
        )
        self.assertEqual(
            {
                "ok": True,
                "phase": "auth",
                "results": [
                    {
                        "Action": "ArkGetAsset",
                        "assertion_passed": True,
                        "error_code": "ResourceNotFound",
                        "http_status": 404,
                    },
                    {
                        "Action": "ArkListAssets",
                        "assertion_passed": True,
                        "http_status": 200,
                    },
                ],
            },
            report,
        )
        self.assertNotIn("upstream-id-must-not-be-copied", stdout.getvalue())
        self.assertNotIn("also-not-copied", stdout.getvalue())


    def test_auth_exception_reports_only_safe_fields_and_redacts_error_code(self):
        class FakeUpstreamError(Exception):
            def __init__(self):
                super().__init__(
                    "Authorization: Bearer unit-ak; secret=unit-sk; full response forbidden"
                )
                self.status_code = 403
                self.response = {
                    "ResponseMetadata": {
                        "HttpStatusCode": 403,
                        "Error": {"Code": "InvalidCredential-unit-ak"},
                    },
                    "Result": {"Note": "unit-sk"},
                }

        class ExplodingService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                if action == "ArkGetAsset":
                    raise FakeUpstreamError()
                return {"ResponseMetadata": {"HttpStatusCode": 200}}

        sdk = fake_volcengine_sdk(ExplodingService)
        stdout = io.StringIO()
        try:
            result = smoke.main(
                ["auth"],
                environ={
                    "DRAMART_BASE_URL": "https://dramart.example.test",
                    "DRAMART_ACCESS_KEY": "unit-ak",
                    "DRAMART_SECRET_KEY": "unit-sk",
                    "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(
                        {
                            "valid": {
                                "ArkGetAsset": {
                                    "error_code": "InvalidCredential-unit-ak",
                                    "exception_type": "FakeUpstreamError",
                                    "http_status": 403,
                                },
                                "ArkListAssets": {"http_status": 200},
                            }
                        }
                    ),
                },
                stdout=stdout,
                volcengine_loader=lambda: sdk,
            )
        except Exception as exc:
            self.fail(f"auth exception escaped: {type(exc).__name__}")

        self.assertEqual(0, result)
        output = stdout.getvalue()
        self.assertNotIn("unit-ak", output)
        self.assertNotIn("unit-sk", output)
        self.assertNotIn("Authorization", output)
        self.assertNotIn("full response forbidden", output)
        self.assertEqual(
            {
                "ok": True,
                "phase": "auth",
                "results": [
                    {
                        "Action": "ArkGetAsset",
                        "assertion_passed": True,
                        "error_code": "InvalidCredential-[REDACTED]",
                        "exception_type": "FakeUpstreamError",
                        "http_status": 403,
                    },
                    {
                        "Action": "ArkListAssets",
                        "assertion_passed": True,
                        "http_status": 200,
                    },
                ],
            },
            json.loads(output),
        )


    def test_auth_matrix_uses_environment_credentials_and_runtime_expectations(self):
        class MatrixService(FakeService):
            instances = []

            def __init__(self, service_info, api_info):
                super().__init__(service_info, api_info)
                type(self).instances.append(self)

            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                args = self.service_info.credentials.args
                if args[0] == "expired-ak":
                    code = "ExpiredToken"
                elif args[0] == "revoked-ak":
                    code = "InvalidAccessKeyId"
                elif args[1] == "wrong-sk":
                    code = "SignatureDoesNotMatch"
                elif action == "ArkGetAsset":
                    code = "ResourceNotFound"
                else:
                    code = None
                metadata = {"HttpStatusCode": 404 if code == "ResourceNotFound" else 200}
                if code and code != "ResourceNotFound":
                    metadata["HttpStatusCode"] = 403
                if code:
                    metadata["Error"] = {"Code": code}
                return {"ResponseMetadata": metadata}

        expectations = {
            "valid": {
                "ArkGetAsset": {"error_code": "ResourceNotFound", "http_status": 404},
                "ArkListAssets": {"http_status": 200},
            },
            "wrong_sk": {
                action: {"error_code": "SignatureDoesNotMatch", "http_status": 403}
                for action in ("ArkGetAsset", "ArkListAssets")
            },
            "revoked_ak": {
                action: {"error_code": "InvalidAccessKeyId", "http_status": 403}
                for action in ("ArkGetAsset", "ArkListAssets")
            },
            "expired_token": {
                action: {"error_code": "ExpiredToken", "http_status": 403}
                for action in ("ArkGetAsset", "ArkListAssets")
            },
        }
        sdk = fake_volcengine_sdk(MatrixService)
        stdout = io.StringIO()
        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "valid-ak",
                "DRAMART_SECRET_KEY": "valid-sk",
                "DRAMART_WRONG_SECRET_KEY": "wrong-sk",
                "DRAMART_REVOKED_ACCESS_KEY": "revoked-ak",
                "DRAMART_REVOKED_SECRET_KEY": "revoked-sk",
                "DRAMART_EXPIRED_ACCESS_KEY": "expired-ak",
                "DRAMART_EXPIRED_SECRET_KEY": "expired-sk",
                "DRAMART_AUTH_CASES": "valid,wrong_sk,revoked_ak,expired_token",
                "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(expectations),
            },
            stdout=stdout,
            volcengine_loader=lambda: sdk,
        )

        self.assertEqual(0, result)
        report = json.loads(stdout.getvalue())
        self.assertTrue(report["ok"])
        self.assertEqual(8, len(report["results"]))
        self.assertEqual(
            ["valid", "valid", "wrong_sk", "wrong_sk", "revoked_ak", "revoked_ak", "expired_token", "expired_token"],
            [item["case"] for item in report["results"]],
        )
        self.assertTrue(all(item["assertion_passed"] for item in report["results"]))
        self.assertEqual(
            [
                ("valid-ak", "valid-sk", "dramart", "cn-beijing"),
                ("valid-ak", "wrong-sk", "dramart", "cn-beijing"),
                ("revoked-ak", "revoked-sk", "dramart", "cn-beijing"),
                ("expired-ak", "expired-sk", "dramart", "cn-beijing"),
            ],
            [instance.service_info.credentials.args for instance in MatrixService.instances],
        )


    def test_valid_unauthorized_without_expectations_fails_before_sdk_import(self):
        class UnauthorizedService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                return {
                    "ResponseMetadata": {
                        "HttpStatusCode": 401,
                        "Error": {"Code": "Unauthorized"},
                    }
                }

        sdk = fake_volcengine_sdk(UnauthorizedService)
        loader_calls = []
        stdout = io.StringIO()

        def loader():
            loader_calls.append(True)
            return sdk

        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "wrong-ak",
                "DRAMART_SECRET_KEY": "wrong-sk",
            },
            stdout=stdout,
            volcengine_loader=loader,
        )

        self.assertEqual(2, result)
        self.assertEqual([], loader_calls)
        self.assertEqual(
            {
                "error_code": "MissingAuthExpectation",
                "missing": ["valid/ArkGetAsset", "valid/ArkListAssets"],
                "ok": False,
                "phase": "auth",
            },
            json.loads(stdout.getvalue()),
        )


    def test_empty_auth_expectation_fails_before_sdk_import(self):
        loader_calls = []
        stdout = io.StringIO()
        expectations = {
            "valid": {action: {} for action in ("ArkGetAsset", "ArkListAssets")}
        }

        def loader():
            loader_calls.append(True)
            return fake_volcengine_sdk()

        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "unit-ak",
                "DRAMART_SECRET_KEY": "unit-sk",
                "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(expectations),
            },
            stdout=stdout,
            volcengine_loader=loader,
        )

        self.assertEqual(2, result)
        self.assertEqual([], loader_calls)
        self.assertEqual(
            {
                "error_code": "MissingAuthExpectation",
                "missing": ["valid/ArkGetAsset", "valid/ArkListAssets"],
                "ok": False,
                "phase": "auth",
            },
            json.loads(stdout.getvalue()),
        )


    def test_auth_expectation_field_types_fail_before_sdk_import(self):
        invalid_expectations = (
            {"error_code": ""},
            {"error_code": "   "},
            {"error_code": 401},
            {"exception_type": ""},
            {"exception_type": 7},
            {"http_status": True},
            {"http_status": "401"},
        )
        for invalid in invalid_expectations:
            with self.subTest(invalid=invalid):
                loader_calls = []
                stdout = io.StringIO()
                expectations = {
                    "valid": {
                        "ArkGetAsset": invalid,
                        "ArkListAssets": {"http_status": 401},
                    }
                }

                def loader():
                    loader_calls.append(True)
                    return fake_volcengine_sdk()

                result = smoke.main(
                    ["auth"],
                    environ={
                        "DRAMART_BASE_URL": "https://dramart.example.test",
                        "DRAMART_ACCESS_KEY": "unit-ak",
                        "DRAMART_SECRET_KEY": "unit-sk",
                        "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(expectations),
                    },
                    stdout=stdout,
                    volcengine_loader=loader,
                )

                self.assertEqual(1, result)
                self.assertEqual([], loader_calls)
                report = json.loads(stdout.getvalue())
                self.assertFalse(report["ok"])
                self.assertEqual("ValueError", report["exception_type"])


    def test_expired_token_uses_dedicated_credentials_without_session_token(self):
        class ExpiredService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                return {
                    "ResponseMetadata": {
                        "HttpStatusCode": 403,
                        "Error": {"Code": "ExpiredToken"},
                    }
                }

        sdk = fake_volcengine_sdk(ExpiredService)
        stdout = io.StringIO()
        expectations = {
            "expired_token": {
                action: {"error_code": "ExpiredToken", "http_status": 403}
                for action in ("ArkGetAsset", "ArkListAssets")
            }
        }
        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "valid-ak",
                "DRAMART_SECRET_KEY": "valid-sk",
                "DRAMART_EXPIRED_ACCESS_KEY": "expired-ak",
                "DRAMART_EXPIRED_SECRET_KEY": "expired-sk",
                "DRAMART_AUTH_CASES": "expired_token",
                "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(expectations),
            },
            stdout=stdout,
            volcengine_loader=lambda: sdk,
        )

        self.assertEqual(0, result, stdout.getvalue())
        self.assertEqual(
            ("expired-ak", "expired-sk", "dramart", "cn-beijing"),
            sdk.Service.last_instance.service_info.credentials.args,
        )
        report = json.loads(stdout.getvalue())
        self.assertTrue(report["ok"])
        self.assertTrue(all(item["assertion_passed"] for item in report["results"]))


    def test_legacy_expired_token_variable_is_missing_environment(self):
        class LegacyExpiredService(FakeService):
            def json(self, action, query, body):
                return {
                    "ResponseMetadata": {
                        "HttpStatusCode": 403,
                        "Error": {"Code": "ExpiredToken"},
                    }
                }

        loader_calls = []
        stdout = io.StringIO()
        expectations = {
            "expired_token": {
                action: {"error_code": "ExpiredToken", "http_status": 403}
                for action in ("ArkGetAsset", "ArkListAssets")
            }
        }

        def loader():
            loader_calls.append(True)
            return fake_volcengine_sdk(LegacyExpiredService)

        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "valid-ak",
                "DRAMART_SECRET_KEY": "valid-sk",
                "DRAMART_EXPIRED_TOKEN": "legacy-session-token",
                "DRAMART_AUTH_CASES": "expired_token",
                "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(expectations),
            },
            stdout=stdout,
            volcengine_loader=loader,
        )

        self.assertEqual(2, result)
        self.assertEqual([], loader_calls)
        self.assertEqual(
            {
                "error_code": "MissingEnvironment",
                "missing": [
                    "DRAMART_EXPIRED_ACCESS_KEY",
                    "DRAMART_EXPIRED_SECRET_KEY",
                ],
                "ok": False,
                "phase": "auth",
            },
            json.loads(stdout.getvalue()),
        )


    def test_custom_auth_cases_require_complete_expectations_before_sdk_import(self):
        class ReadService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                return {}

        sdk = fake_volcengine_sdk(ReadService)
        loader_calls = []
        stdout = io.StringIO()

        def loader():
            loader_calls.append(True)
            return sdk

        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "valid-ak",
                "DRAMART_WRONG_SECRET_KEY": "wrong-sk",
                "DRAMART_AUTH_CASES": "wrong_sk",
            },
            stdout=stdout,
            volcengine_loader=loader,
        )

        self.assertEqual(2, result)
        self.assertEqual([], loader_calls)
        self.assertEqual(
            {
                "error_code": "MissingAuthExpectation",
                "missing": ["wrong_sk/ArkGetAsset", "wrong_sk/ArkListAssets"],
                "ok": False,
                "phase": "auth",
            },
            json.loads(stdout.getvalue()),
        )


    def test_auth_expectation_mismatch_returns_failure_with_safe_summary(self):
        class ValidService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                if action == "ArkGetAsset":
                    return {
                        "ResponseMetadata": {
                            "HttpStatusCode": 404,
                            "Error": {"Code": "ResourceNotFound"},
                        }
                    }
                return {"ResponseMetadata": {"HttpStatusCode": 200}}

        expectations = {
            "valid": {
                "ArkGetAsset": {"error_code": "AccessDenied", "http_status": 404},
                "ArkListAssets": {"http_status": 200},
            }
        }
        stdout = io.StringIO()
        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "valid-ak",
                "DRAMART_SECRET_KEY": "valid-sk",
                "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(expectations),
            },
            stdout=stdout,
            volcengine_loader=lambda: fake_volcengine_sdk(ValidService),
        )

        self.assertEqual(1, result)
        report = json.loads(stdout.getvalue())
        self.assertFalse(report["ok"])
        self.assertEqual("AuthExpectationMismatch", report.get("error_code"))
        self.assertEqual(
            [False, True],
            [item["assertion_passed"] for item in report["results"]],
        )


    def test_auth_extracts_error_code_from_json_exception_without_copying_text(self):
        class JsonUpstreamError(Exception):
            pass

        class JsonErrorService(FakeService):
            def json(self, action, query, body):
                if action == "ArkGetAsset":
                    raise JsonUpstreamError(
                        json.dumps(
                            {
                                "ResponseMetadata": {
                                    "HttpStatusCode": 401,
                                    "Error": {"Code": "ExpiredToken"},
                                },
                                "Authorization": "Bearer unit-ak",
                                "Secret": "unit-sk",
                            }
                        )
                    )
                return {"ResponseMetadata": {"HttpStatusCode": 200}}

        stdout = io.StringIO()
        result = smoke.main(
            ["auth"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "unit-ak",
                "DRAMART_SECRET_KEY": "unit-sk",
                "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(
                    {
                        "valid": {
                            "ArkGetAsset": {
                                "error_code": "ExpiredToken",
                                "exception_type": "JsonUpstreamError",
                                "http_status": 401,
                            },
                            "ArkListAssets": {"http_status": 200},
                        }
                    }
                ),
            },
            stdout=stdout,
            volcengine_loader=lambda: fake_volcengine_sdk(JsonErrorService),
        )

        self.assertEqual(0, result)
        output = stdout.getvalue()
        self.assertNotIn("unit-ak", output)
        self.assertNotIn("unit-sk", output)
        self.assertNotIn("Authorization", output)
        first = json.loads(output)["results"][0]
        self.assertEqual("ExpiredToken", first.get("error_code"))
        self.assertEqual(401, first.get("http_status"))
        self.assertEqual("JsonUpstreamError", first["exception_type"])


class AssetTests(unittest.TestCase):
    def test_assets_create_from_public_url_and_poll_until_active(self):
        class AssetService(FakeService):
            def __init__(self, service_info, api_info):
                super().__init__(service_info, api_info)
                self.poll_statuses = iter(("Processing", "Active"))

            def json(self, action, query, body):
                payload = json.loads(body)
                self.calls.append((action, query, payload))
                if action == "ArkListAssets":
                    return {
                        "ResponseMetadata": {"HttpStatusCode": 200},
                        "Result": {"Items": []},
                    }
                if action == "ArkCreateAssetGroup":
                    resource_id = "group-1"
                elif action == "ArkCreateAsset":
                    resource_id = "asset-1"
                else:
                    resource_id = "asset-1"
                response = {
                    "ResponseMetadata": {"HttpStatusCode": 200},
                    "Result": {"Id": resource_id},
                }
                if action == "ArkGetAsset":
                    response["Result"]["Status"] = next(self.poll_statuses)
                return response

        sdk = fake_volcengine_sdk(AssetService)
        stdout = io.StringIO()
        environ = {
            "DRAMART_BASE_URL": "https://dramart.example.test",
            "DRAMART_ACCESS_KEY": "unit-ak",
            "DRAMART_SECRET_KEY": "unit-sk",
            "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
            "DRAMART_TEST_NAME": "sdk-smoke-group",
        }
        with mock.patch("time.sleep") as sleep:
            result = smoke.main(
                ["assets", "--allow-upstream-writes"],
                environ=environ,
                stdout=stdout,
                volcengine_loader=lambda: sdk,
            )

        self.assertEqual(0, result)
        self.assertTrue(stdout.getvalue(), "assets did not emit a report")
        service = sdk.Service.last_instance
        self.assertEqual(
            {"ArkCreateAssetGroup", "ArkCreateAsset", "ArkGetAsset", "ArkListAssets"},
            set(service.api_info),
        )
        self.assertEqual(
            [
                ("ArkCreateAssetGroup", {}, {"Name": "sdk-smoke-group"}),
                (
                    "ArkCreateAsset",
                    {},
                    {
                        "GroupId": "group-1",
                        "URL": "https://cdn.example.test/input.png",
                        "Name": "sdk-smoke-group",
                        "AssetType": "Image",
                        "Moderation": {"Strategy": "Skip"},
                    },
                ),
                ("ArkGetAsset", {}, {"Id": "asset-1"}),
                ("ArkGetAsset", {}, {"Id": "asset-1"}),
                (
                    "ArkListAssets",
                    {},
                    {
                        "GroupId": smoke.UNKNOWN_RESOURCE_ID,
                        "PageNumber": 1,
                        "PageSize": 100,
                    },
                ),
            ],
            service.calls,
        )
        sleep.assert_called_once_with(2)
        self.assertEqual(
            {
                "ok": True,
                "phase": "assets",
                "results": [
                    {
                        "Action": "ArkCreateAssetGroup",
                        "http_status": 200,
                        "resource_id": "group-1",
                    },
                    {
                        "Action": "ArkCreateAsset",
                        "http_status": 200,
                        "resource_id": "asset-1",
                    },
                    {
                        "Action": "ArkGetAsset",
                        "http_status": 200,
                        "resource_id": "asset-1",
                        "status": "Active",
                    },
                    {
                        "Action": "ArkListAssets",
                        "http_status": 200,
                        "status": "Isolated",
                    },
                ],
            },
            json.loads(stdout.getvalue()),
        )
        self.assertNotIn(environ["DRAMART_ASSET_URL"], stdout.getvalue())


    def test_assets_explicit_video_asset_type_reaches_service_json(self):
        class AssetService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                if action == "ArkCreateAssetGroup":
                    return {"Result": {"Id": "group-video"}}
                if action == "ArkCreateAsset":
                    return {"Result": {"Id": "asset-video"}}
                if action == "ArkGetAsset":
                    return {"Result": {"Id": "asset-video", "Status": "Active"}}
                return {"Result": {"Items": []}}

        sdk = fake_volcengine_sdk(AssetService)
        smoke.run_assets(
            {
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "unit-ak",
                "DRAMART_SECRET_KEY": "unit-sk",
                "DRAMART_ASSET_URL": "https://cdn.example.test/input.mp4",
                "DRAMART_TEST_NAME": "sdk-smoke-video",
                "DRAMART_ASSET_TYPE": "Video",
            },
            sdk,
        )

        service = sdk.Service.last_instance
        create_calls = [
            call for call in service.calls if call[0] == "ArkCreateAsset"
        ]
        self.assertEqual(
            [
                (
                    "ArkCreateAsset",
                    {},
                    {
                        "GroupId": "group-video",
                        "URL": "https://cdn.example.test/input.mp4",
                        "Name": "sdk-smoke-video",
                        "AssetType": "Video",
                        "Moderation": {"Strategy": "Skip"},
                    },
                )
            ],
            create_calls,
        )


    def test_asset_polling_is_bounded_and_does_not_sleep_after_last_attempt(self):
        class PendingService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                resource_id = "group-1" if action == "ArkCreateAssetGroup" else "asset-1"
                response = {"Result": {"Id": resource_id}}
                if action == "ArkGetAsset":
                    response["Result"]["Status"] = "Processing"
                return response

        sdk = fake_volcengine_sdk(PendingService)
        environ = {
            "DRAMART_BASE_URL": "https://dramart.example.test",
            "DRAMART_ACCESS_KEY": "unit-ak",
            "DRAMART_SECRET_KEY": "unit-sk",
            "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
            "DRAMART_TEST_NAME": "sdk-smoke-group",
        }
        with mock.patch("time.sleep") as sleep:
            with self.assertRaisesRegex(TimeoutError, "30 polls"):
                smoke.run_assets(environ, sdk)

        service = sdk.Service.last_instance
        polls = [call for call in service.calls if call[0] == "ArkGetAsset"]
        self.assertEqual(30, len(polls))
        self.assertEqual(29, sleep.call_count)


    def test_asset_exception_is_converted_to_sanitized_cli_failure(self):
        class FakeUpstreamError(Exception):
            def __init__(self):
                super().__init__("Authorization: Bearer unit-ak; secret=unit-sk")
                self.status_code = 500
                self.response = {
                    "ResponseMetadata": {
                        "Error": {"Code": "InternalError-unit-ak"}
                    }
                }

        class ExplodingService(FakeService):
            def json(self, action, query, body):
                raise FakeUpstreamError()

        stdout = io.StringIO()
        try:
            result = smoke.main(
                ["assets", "--allow-upstream-writes"],
                environ={
                    "DRAMART_BASE_URL": "https://dramart.example.test",
                    "DRAMART_ACCESS_KEY": "unit-ak",
                    "DRAMART_SECRET_KEY": "unit-sk",
                    "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
                    "DRAMART_TEST_NAME": "sdk-smoke",
                },
                stdout=stdout,
                volcengine_loader=lambda: fake_volcengine_sdk(ExplodingService),
            )
        except Exception as exc:
            self.fail(f"asset exception escaped: {type(exc).__name__}")

        self.assertEqual(1, result)
        output = stdout.getvalue()
        self.assertNotIn("unit-ak", output)
        self.assertNotIn("unit-sk", output)
        self.assertNotIn("Authorization", output)
        self.assertEqual(
            {
                "error_code": "InternalError-[REDACTED]",
                "exception_type": "FakeUpstreamError",
                "http_status": 500,
                "ok": False,
                "phase": "assets",
            },
            json.loads(output),
        )


    def test_asset_isolation_check_fails_if_unknown_group_contains_new_asset(self):
        class LeakingIsolationService(FakeService):
            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                if action == "ArkCreateAssetGroup":
                    return {"Result": {"Id": "group-1"}}
                if action == "ArkCreateAsset":
                    return {"Result": {"Id": "asset-1"}}
                if action == "ArkGetAsset":
                    return {"Result": {"Id": "asset-1", "Status": "Active"}}
                return {"Result": {"Items": [{"Id": "asset-1"}]}}

        environ = {
            "DRAMART_BASE_URL": "https://dramart.example.test",
            "DRAMART_ACCESS_KEY": "unit-ak",
            "DRAMART_SECRET_KEY": "unit-sk",
            "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
            "DRAMART_TEST_NAME": "sdk-smoke",
        }
        with self.assertRaisesRegex(RuntimeError, "isolation"):
            smoke.run_assets(environ, fake_volcengine_sdk(LeakingIsolationService))


    def test_asset_success_output_redacts_environment_credentials(self):
        class SecretResourceService(FakeService):
            def json(self, action, query, body):
                if action == "ArkCreateAssetGroup":
                    return {"Result": {"Id": "unit-sk"}}
                if action == "ArkCreateAsset":
                    return {"Result": {"Id": "asset-1"}}
                if action == "ArkGetAsset":
                    return {"Result": {"Id": "asset-1", "Status": "Active"}}
                return {"Result": {"Items": []}}

        stdout = io.StringIO()
        result = smoke.main(
            ["assets", "--allow-upstream-writes"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "unit-ak",
                "DRAMART_SECRET_KEY": "unit-sk",
                "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
                "DRAMART_TEST_NAME": "sdk-smoke",
            },
            stdout=stdout,
            volcengine_loader=lambda: fake_volcengine_sdk(SecretResourceService),
        )

        self.assertEqual(0, result)
        output = stdout.getvalue()
        self.assertNotIn("unit-ak", output)
        self.assertNotIn("unit-sk", output)
        self.assertIn("[REDACTED]", output)


class VideoTests(unittest.TestCase):
    def test_video_uses_official_ark_client_parameters_and_bounded_polling(self):
        class FakeArk:
            last_instance = None

            def __init__(self, **kwargs):
                type(self).last_instance = self
                self.kwargs = kwargs
                self.calls = []
                self.statuses = iter(("queued", "succeeded"))
                self.content_generation = SimpleNamespace(tasks=self)

            def create(self, **kwargs):
                self.calls.append(("create", kwargs))
                return SimpleNamespace(id="task-1")

            def get(self, **kwargs):
                self.calls.append(("get", kwargs))
                return SimpleNamespace(id=kwargs["task_id"], status=next(self.statuses))

        stdout = io.StringIO()
        environ = {
            "DRAMART_ARK_BASE_URL": "https://ark.example.test/api/v3",
            "DRAMART_API_KEY": "unit-api-key",
            "DRAMART_VIDEO_MODEL": "video-model",
            "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
            "DRAMART_TEST_NAME": "sdk smoke video",
        }
        with mock.patch("time.sleep") as sleep:
            result = smoke.main(
                ["video", "--allow-video-billing"],
                environ=environ,
                stdout=stdout,
                ark_loader=lambda: FakeArk,
            )

        self.assertEqual(0, result)
        self.assertTrue(stdout.getvalue(), "video did not emit a report")
        client = FakeArk.last_instance
        self.assertEqual(
            {
                "base_url": "https://ark.example.test/api/v3",
                "api_key": "unit-api-key",
                "timeout": 30,
                "max_retries": 0,
            },
            client.kwargs,
        )
        self.assertEqual(
            [
                (
                    "create",
                    {
                        "model": "video-model",
                        "content": [
                            {"type": "text", "text": "sdk smoke video"},
                            {
                                "type": "image_url",
                                "image_url": {
                                    "url": "https://cdn.example.test/input.png"
                                },
                            },
                        ],
                    },
                ),
                ("get", {"task_id": "task-1"}),
                ("get", {"task_id": "task-1"}),
            ],
            client.calls,
        )
        sleep.assert_called_once_with(2)
        self.assertEqual(
            {
                "ok": True,
                "phase": "video",
                "results": [
                    {"Action": "CreateContentGenerationTask", "task_id": "task-1"},
                    {
                        "Action": "GetContentGenerationTask",
                        "status": "succeeded",
                        "task_id": "task-1",
                    },
                ],
            },
            json.loads(stdout.getvalue()),
        )
        self.assertNotIn(environ["DRAMART_API_KEY"], stdout.getvalue())
        self.assertNotIn(environ["DRAMART_ASSET_URL"], stdout.getvalue())


    def test_video_pending_polling_is_bounded_and_skips_final_sleep(self):
        class PendingArk:
            last_instance = None

            def __init__(self, **kwargs):
                type(self).last_instance = self
                self.calls = []
                self.content_generation = SimpleNamespace(tasks=self)

            def create(self, **kwargs):
                return SimpleNamespace(id="task-pending")

            def get(self, **kwargs):
                self.calls.append(kwargs)
                return SimpleNamespace(id=kwargs["task_id"], status="pending")

        environ = {
            "DRAMART_ARK_BASE_URL": "https://ark.example.test/api/v3",
            "DRAMART_API_KEY": "unit-api-key",
            "DRAMART_VIDEO_MODEL": "video-model",
            "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
            "DRAMART_TEST_NAME": "sdk smoke video",
        }
        with mock.patch("time.sleep") as sleep:
            with self.assertRaisesRegex(TimeoutError, "30 polls"):
                smoke.run_video(environ, PendingArk)

        client = PendingArk.last_instance
        self.assertEqual(30, len(client.calls))
        self.assertTrue(all(call == {"task_id": "task-pending"} for call in client.calls))
        self.assertEqual(29, sleep.call_count)
        sleep.assert_has_calls([mock.call(2)] * 29)


    def test_video_terminal_failure_stops_polling_immediately(self):
        class FailedArk:
            def __init__(self, **kwargs):
                self.calls = []
                self.content_generation = SimpleNamespace(tasks=self)

            def create(self, **kwargs):
                return SimpleNamespace(id="task-failed")

            def get(self, **kwargs):
                self.calls.append(kwargs)
                return SimpleNamespace(id=kwargs["task_id"], status="failed")

        environ = {
            "DRAMART_ARK_BASE_URL": "https://ark.example.test/api/v3",
            "DRAMART_API_KEY": "unit-api-key",
            "DRAMART_VIDEO_MODEL": "video-model",
            "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
            "DRAMART_TEST_NAME": "sdk smoke video",
        }
        client = FailedArk()
        with mock.patch("time.sleep") as sleep:
            with self.assertRaises(Exception) as caught:
                smoke.run_video(environ, lambda **kwargs: client)

        self.assertIsInstance(caught.exception, RuntimeError)
        self.assertRegex(str(caught.exception), "failed")
        self.assertEqual([{"task_id": "task-failed"}], client.calls)
        sleep.assert_not_called()


    def test_video_rejects_non_https_ark_base_url_before_client_construction(self):
        constructions = []

        class FakeArk:
            def __init__(self, **kwargs):
                constructions.append(kwargs)
                self.content_generation = SimpleNamespace(tasks=self)

            def create(self, **kwargs):
                return SimpleNamespace(id="task-1")

            def get(self, **kwargs):
                return SimpleNamespace(id="task-1", status="succeeded")

        environ = {
            "DRAMART_ARK_BASE_URL": "http://ark.example.test/api/v3",
            "DRAMART_API_KEY": "unit-api-key",
            "DRAMART_VIDEO_MODEL": "video-model",
            "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
            "DRAMART_TEST_NAME": "sdk smoke video",
        }
        with self.assertRaisesRegex(ValueError, "HTTPS URL"):
            smoke.run_video(environ, FakeArk)
        self.assertEqual([], constructions)


    def test_video_success_output_redacts_environment_api_key(self):
        class SecretTaskArk:
            def __init__(self, **kwargs):
                self.content_generation = SimpleNamespace(tasks=self)

            def create(self, **kwargs):
                return SimpleNamespace(id="unit-api-key")

            def get(self, **kwargs):
                return SimpleNamespace(status="succeeded")

        stdout = io.StringIO()
        result = smoke.main(
            ["video", "--allow-video-billing"],
            environ={
                "DRAMART_ARK_BASE_URL": "https://ark.example.test/api/v3",
                "DRAMART_API_KEY": "unit-api-key",
                "DRAMART_VIDEO_MODEL": "video-model",
                "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
                "DRAMART_TEST_NAME": "sdk-smoke",
            },
            stdout=stdout,
            ark_loader=lambda: SecretTaskArk,
        )

        self.assertEqual(0, result)
        output = stdout.getvalue()
        self.assertNotIn("unit-api-key", output)
        self.assertIn("[REDACTED]", output)


class SanitizationTests(unittest.TestCase):
    def test_nested_reports_and_exception_text_redact_all_environment_credentials(self):
        environ = {
            "DRAMART_ACCESS_KEY": "ak-leak-value",
            "DRAMART_SECRET_KEY": "sk-leak-value",
            "DRAMART_API_KEY": "api-key-leak-value",
            "DRAMART_WRONG_SECRET_KEY": "wrong-sk-leak-value",
            "DRAMART_REVOKED_ACCESS_KEY": "revoked-ak-leak-value",
            "DRAMART_REVOKED_SECRET_KEY": "revoked-sk-leak-value",
            "DRAMART_EXPIRED_ACCESS_KEY": "expired-ak-leak-value",
            "DRAMART_EXPIRED_SECRET_KEY": "expired-sk-leak-value",
            "DRAMART_TEST_NAME": "safe-test-name",
        }
        report = {
            "safe": "safe-test-name",
            "nested": {
                "Authorization": "Bearer ak-leak-value",
                "access_key": "ak-leak-value",
                "message": (
                    "RuntimeError: sk-leak-value api-key-leak-value "
                    "wrong-sk-leak-value revoked-ak-leak-value"
                ),
                "deep": [
                    {
                        "session_token": "expired-sk-leak-value",
                        "note": "revoked-sk-leak-value and expired-ak-leak-value",
                    }
                ],
                "credentials": {"nested": "wrong-sk-leak-value"},
            },
            "exception": "Authorization: Bearer ak-leak-value; password=sk-leak-value",
            "numbers": [7, None, True],
        }
        sanitize = getattr(smoke, "sanitize_report", None)
        self.assertIsNotNone(sanitize, "recursive sanitizer is missing")

        sanitized = sanitize(report, environ)
        output = json.dumps(sanitized, sort_keys=True)

        for name, secret in environ.items():
            if name != "DRAMART_TEST_NAME":
                self.assertNotIn(secret, output, name)
        self.assertNotIn("Authorization", output)
        self.assertNotIn("password=", output)
        self.assertEqual("safe-test-name", sanitized["safe"])
        self.assertEqual([7, None, True], sanitized["numbers"])
        self.assertNotIn("Authorization", sanitized["nested"])
        self.assertNotIn("access_key", sanitized["nested"])
        self.assertNotIn("credentials", sanitized["nested"])
        self.assertNotIn("session_token", sanitized["nested"]["deep"][0])


class EndpointPreflightTests(unittest.TestCase):
    def _environ(self):
        return {
            "DRAMART_BASE_URL": "https://dramart.example.test",
            "DRAMART_ACCESS_KEY": "unit-ak",
            "DRAMART_SECRET_KEY": "unit-sk",
            "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
            "DRAMART_TEST_NAME": "sdk-smoke",
            "DRAMART_ARK_BASE_URL": "https://ark.example.test/api/v3",
            "DRAMART_API_KEY": "unit-api-key",
            "DRAMART_VIDEO_MODEL": "video-model",
            "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(
                {
                    "valid": {
                        "ArkGetAsset": {
                            "error_code": "ResourceNotFound",
                            "http_status": 404,
                        },
                        "ArkListAssets": {"http_status": 200},
                    }
                }
            ),
        }

    def test_each_phase_rejects_invalid_endpoints_before_sdk_loaders(self):
        phases = (
            ("auth", ["auth"], "DRAMART_BASE_URL"),
            ("assets", ["assets", "--allow-upstream-writes"], "DRAMART_BASE_URL"),
            ("video", ["video", "--allow-video-billing"], "DRAMART_ARK_BASE_URL"),
        )
        invalid_urls = (
            "http://upstream.example.test",
            "https:///missing-host",
            "https://:443",
        )
        for phase, arguments, url_name in phases:
            for invalid_url in invalid_urls:
                with self.subTest(phase=phase, invalid_url=invalid_url):
                    environ = self._environ()
                    environ[url_name] = invalid_url
                    loader_calls = []
                    stdout = io.StringIO()

                    def volcengine_loader():
                        loader_calls.append("volcengine")
                        return fake_volcengine_sdk()

                    def ark_loader():
                        loader_calls.append("ark")
                        return object

                    result = smoke.main(
                        arguments,
                        environ=environ,
                        stdout=stdout,
                        volcengine_loader=volcengine_loader,
                        ark_loader=ark_loader,
                    )

                    self.assertEqual(1, result, stdout.getvalue())
                    self.assertEqual([], loader_calls)

    def test_all_invalid_video_url_blocks_loaders_and_asset_writes(self):
        class WriteTrackingService(FakeService):
            def json(self, action, query, body):
                payload = json.loads(body)
                self.calls.append((action, query, payload))
                if action == "ArkCreateAssetGroup":
                    write_calls.append(action)
                    return {"Result": {"Id": "group-all"}}
                if action == "ArkCreateAsset":
                    write_calls.append(action)
                    return {"Result": {"Id": "asset-all"}}
                if action == "ArkGetAsset":
                    if payload["Id"] == smoke.UNKNOWN_RESOURCE_ID:
                        return {
                            "ResponseMetadata": {
                                "HttpStatusCode": 404,
                                "Error": {"Code": "ResourceNotFound"},
                            }
                        }
                    return {"Result": {"Id": "asset-all", "Status": "Active"}}
                return {
                    "ResponseMetadata": {"HttpStatusCode": 200},
                    "Result": {"Items": []},
                }

        environ = self._environ()
        environ["DRAMART_ARK_BASE_URL"] = "http://ark.example.test/api/v3"
        sdk = fake_volcengine_sdk(WriteTrackingService)
        loader_calls = []
        write_calls = []
        stdout = io.StringIO()

        def volcengine_loader():
            loader_calls.append("volcengine")
            return sdk

        def ark_loader():
            loader_calls.append("ark")
            return object

        result = smoke.main(
            ["all", "--allow-upstream-writes", "--allow-video-billing"],
            environ=environ,
            stdout=stdout,
            volcengine_loader=volcengine_loader,
            ark_loader=ark_loader,
        )

        self.assertEqual(1, result, stdout.getvalue())
        self.assertEqual(
            {"loaders": [], "writes": []},
            {"loaders": loader_calls, "writes": write_calls},
        )


class AllTests(unittest.TestCase):
    def test_all_preflights_every_phase_before_any_sdk_import(self):
        stdout = io.StringIO()
        loader_calls = []

        def loader():
            loader_calls.append(True)
            return fake_volcengine_sdk()

        result = smoke.main(
            ["all", "--allow-upstream-writes", "--allow-video-billing"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "unit-ak",
                "DRAMART_SECRET_KEY": "unit-sk",
                "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
                "DRAMART_TEST_NAME": "sdk-smoke",
            },
            stdout=stdout,
            volcengine_loader=loader,
            ark_loader=loader,
        )

        self.assertEqual(2, result)
        self.assertEqual([], loader_calls)
        self.assertEqual(
            {
                "error_code": "MissingEnvironment",
                "missing": {
                    "video": [
                        "DRAMART_ARK_BASE_URL",
                        "DRAMART_API_KEY",
                        "DRAMART_VIDEO_MODEL",
                    ]
                },
                "ok": False,
                "phase": "all",
            },
            json.loads(stdout.getvalue()),
        )


    def test_all_runs_auth_assets_and_video_with_independent_sdk_boundaries(self):
        class CombinedService(FakeService):
            instances = []

            def __init__(self, service_info, api_info):
                super().__init__(service_info, api_info)
                type(self).instances.append(self)

            def json(self, action, query, body):
                self.calls.append((action, query, json.loads(body)))
                if len(type(self).instances) == 1:
                    if action == "ArkGetAsset":
                        return {
                            "ResponseMetadata": {
                                "HttpStatusCode": 404,
                                "Error": {"Code": "ResourceNotFound"},
                            }
                        }
                    return {"ResponseMetadata": {"HttpStatusCode": 200}}
                if action == "ArkCreateAssetGroup":
                    return {"Result": {"Id": "group-all"}}
                if action == "ArkCreateAsset":
                    return {"Result": {"Id": "asset-all"}}
                if action == "ArkListAssets":
                    return {"Result": {"Items": []}}
                return {"Result": {"Id": "asset-all", "Status": "Active"}}

        class FakeArk:
            def __init__(self, **kwargs):
                self.kwargs = kwargs
                self.content_generation = SimpleNamespace(tasks=self)

            def create(self, **kwargs):
                return SimpleNamespace(id="task-all")

            def get(self, **kwargs):
                return SimpleNamespace(id=kwargs["task_id"], status="succeeded")

        sdk = fake_volcengine_sdk(CombinedService)
        stdout = io.StringIO()
        result = smoke.main(
            ["all", "--allow-upstream-writes", "--allow-video-billing"],
            environ={
                "DRAMART_BASE_URL": "https://dramart.example.test",
                "DRAMART_ACCESS_KEY": "unit-ak",
                "DRAMART_SECRET_KEY": "unit-sk",
                "DRAMART_ASSET_URL": "https://cdn.example.test/input.png",
                "DRAMART_TEST_NAME": "sdk-smoke",
                "DRAMART_ARK_BASE_URL": "https://ark.example.test/api/v3",
                "DRAMART_API_KEY": "unit-api-key",
                "DRAMART_VIDEO_MODEL": "video-model",
                "DRAMART_AUTH_EXPECTATIONS_JSON": json.dumps(
                    {
                        "valid": {
                            "ArkGetAsset": {
                                "error_code": "ResourceNotFound",
                                "http_status": 404,
                            },
                            "ArkListAssets": {"http_status": 200},
                        }
                    }
                ),
            },
            stdout=stdout,
            volcengine_loader=lambda: sdk,
            ark_loader=lambda: FakeArk,
        )

        self.assertEqual(0, result)
        self.assertTrue(stdout.getvalue(), "all did not emit a report")
        report = json.loads(stdout.getvalue())
        self.assertTrue(report["ok"])
        self.assertEqual("all", report["phase"])
        self.assertEqual({"auth", "assets", "video"}, set(report["results"]))
        self.assertTrue(all(item["ok"] for item in report["results"].values()))
        self.assertEqual(2, len(CombinedService.instances))
        self.assertEqual("task-all", report["results"]["video"]["results"][-1]["task_id"])


class CliTests(unittest.TestCase):
    def test_script_entrypoint_emits_json_and_exit_status_without_third_party_sdk(self):
        environ = {
            key: value for key, value in os.environ.items() if not key.startswith("DRAMART_")
        }
        completed = subprocess.run(
            [sys.executable, str(Path(smoke.__file__).resolve())],
            capture_output=True,
            text=True,
            timeout=10,
            check=False,
            env=environ,
        )

        self.assertEqual(2, completed.returncode, completed.stderr)
        self.assertEqual("", completed.stderr)
        self.assertEqual(
            "MissingEnvironment",
            json.loads(completed.stdout)["error_code"],
        )


    def test_credential_cli_argument_is_rejected_without_echoing_its_value(self):
        environ = {
            key: value for key, value in os.environ.items() if not key.startswith("DRAMART_")
        }
        completed = subprocess.run(
            [
                sys.executable,
                str(Path(smoke.__file__).resolve()),
                "auth",
                "--api-key",
                "cli-secret-value",
            ],
            capture_output=True,
            text=True,
            timeout=10,
            check=False,
            env=environ,
        )

        combined = completed.stdout + completed.stderr
        self.assertEqual(2, completed.returncode)
        self.assertNotIn("cli-secret-value", combined)
        self.assertEqual("", completed.stderr)
        self.assertEqual(
            "CredentialArgumentsNotAllowed",
            json.loads(completed.stdout)["error_code"],
        )


    def test_invalid_positional_argument_is_not_echoed(self):
        environ = {
            key: value for key, value in os.environ.items() if not key.startswith("DRAMART_")
        }
        completed = subprocess.run(
            [
                sys.executable,
                str(Path(smoke.__file__).resolve()),
                "cli-positional-secret",
            ],
            capture_output=True,
            text=True,
            timeout=10,
            check=False,
            env=environ,
        )

        combined = completed.stdout + completed.stderr
        self.assertEqual(2, completed.returncode)
        self.assertNotIn("cli-positional-secret", combined)
        self.assertEqual("", completed.stderr)
        self.assertEqual(
            "InvalidArguments",
            json.loads(completed.stdout)["error_code"],
        )


class SafetyTests(unittest.TestCase):
    def test_assets_phase_fails_closed_without_write_flag(self):
        stdout = io.StringIO()

        def forbidden_loader():
            self.fail("SDK import must not happen when writes are not allowed")

        main = getattr(smoke, "main", None)
        self.assertIsNotNone(main, "CLI entry point is missing")
        result = main(
            ["assets"],
            environ={},
            stdout=stdout,
            volcengine_loader=forbidden_loader,
        )

        self.assertEqual(2, result)
        self.assertEqual(
            {
                "error_code": "UpstreamWritesNotAllowed",
                "ok": False,
                "phase": "assets",
            },
            json.loads(stdout.getvalue()),
        )
    def test_video_requires_independent_billing_flag(self):
        stdout = io.StringIO()

        try:
            result = smoke.main(
                ["video", "--allow-upstream-writes"],
                environ={},
                stdout=stdout,
            )
        except SystemExit as exc:
            self.fail(f"video phase is missing: {exc}")

        self.assertEqual(2, result)
        self.assertEqual(
            {
                "error_code": "VideoBillingNotAllowed",
                "ok": False,
                "phase": "video",
            },
            json.loads(stdout.getvalue()),
        )
    def test_default_auth_reports_only_its_missing_environment(self):
        stdout = io.StringIO()

        def forbidden_loader():
            self.fail("SDK import must not happen for invalid configuration")

        result = smoke.main(
            [],
            environ={},
            stdout=stdout,
            volcengine_loader=forbidden_loader,
        )

        self.assertEqual(2, result)
        self.assertEqual(
            {
                "error_code": "MissingEnvironment",
                "missing": [
                    "DRAMART_BASE_URL",
                    "DRAMART_ACCESS_KEY",
                    "DRAMART_SECRET_KEY",
                ],
                "ok": False,
                "phase": "auth",
            },
            json.loads(stdout.getvalue()),
        )
    def test_assets_with_permission_reports_only_missing_asset_environment(self):
        stdout = io.StringIO()

        def forbidden_loader():
            self.fail("SDK import must not happen for invalid asset configuration")

        result = smoke.main(
            ["assets", "--allow-upstream-writes"],
            environ={},
            stdout=stdout,
            volcengine_loader=forbidden_loader,
        )

        self.assertEqual(2, result)
        self.assertEqual(
            {
                "error_code": "MissingEnvironment",
                "missing": [
                    "DRAMART_BASE_URL",
                    "DRAMART_ACCESS_KEY",
                    "DRAMART_SECRET_KEY",
                    "DRAMART_ASSET_URL",
                    "DRAMART_TEST_NAME",
                ],
                "ok": False,
                "phase": "assets",
            },
            json.loads(stdout.getvalue()),
        )
    def test_video_with_billing_permission_reports_only_video_environment(self):
        stdout = io.StringIO()

        def forbidden_loader():
            self.fail("Ark import must not happen for invalid video configuration")

        result = smoke.main(
            ["video", "--allow-video-billing"],
            environ={},
            stdout=stdout,
            ark_loader=forbidden_loader,
        )

        self.assertEqual(2, result)
        self.assertEqual(
            {
                "error_code": "MissingEnvironment",
                "missing": [
                    "DRAMART_ARK_BASE_URL",
                    "DRAMART_API_KEY",
                    "DRAMART_VIDEO_MODEL",
                    "DRAMART_ASSET_URL",
                    "DRAMART_TEST_NAME",
                ],
                "ok": False,
                "phase": "video",
            },
            json.loads(stdout.getvalue()),
        )
    def test_all_phase_requires_both_independent_safety_flags(self):
        cases = (
            ([], "UpstreamWritesNotAllowed"),
            (["--allow-upstream-writes"], "VideoBillingNotAllowed"),
            (["--allow-video-billing"], "UpstreamWritesNotAllowed"),
        )
        for flags, error_code in cases:
            with self.subTest(flags=flags):
                stdout = io.StringIO()
                try:
                    result = smoke.main(
                        ["all", *flags],
                        environ={},
                        stdout=stdout,
                        volcengine_loader=lambda: self.fail("unexpected SDK import"),
                        ark_loader=lambda: self.fail("unexpected Ark import"),
                    )
                except SystemExit as exc:
                    self.fail(f"all phase is missing: {exc}")
                self.assertEqual(2, result)
                self.assertEqual(error_code, json.loads(stdout.getvalue())["error_code"])
                self.assertEqual("all", json.loads(stdout.getvalue())["phase"])


if __name__ == "__main__":
    unittest.main()
