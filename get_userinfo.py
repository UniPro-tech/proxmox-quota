from __future__ import annotations

import base64
import json
import os
import re
import sys
import time
from getpass import getpass
from http.client import HTTPException
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import quote_plus, urlencode
from urllib.request import Request, urlopen

ISSUER_URL = "https://auth.uniproject.jp"
USERINFO_URL = f"{ISSUER_URL}/userinfo"
DEVICE_GRANT_TYPE = "urn:ietf:params:oauth:grant-type:device_code"
TOKEN_ENV = "UNIPROJECT_ACCESS_TOKEN"
CLIENT_ID_ENV = "UNIQUE_OIDC_CLIENT_ID"
CLIENT_SECRET_ENV = "UNIQUE_OIDC_CLIENT_SECRET"


class UniQueError(Exception):
    pass


def client_credentials() -> tuple[str, str] | None:
    client_id = os.environ.get(CLIENT_ID_ENV)
    client_secret = os.environ.get(CLIENT_SECRET_ENV)
    env_file = Path(__file__).with_name(".env")
    if (not client_id or not client_secret) and env_file.is_file():
        try:
            from dotenv import dotenv_values
        except ImportError:
            raise UniQueError(".env の読み込みには python-dotenv が必要です。") from None
        settings = dotenv_values(env_file)
        client_id = client_id or settings.get(CLIENT_ID_ENV)
        client_secret = client_secret or settings.get(CLIENT_SECRET_ENV)

    if client_id and client_secret:
        return client_id, client_secret
    if client_id or client_secret:
        raise UniQueError(f"{CLIENT_ID_ENV} と {CLIENT_SECRET_ENV} の両方を設定してください。")
    return None


def request_json(
    url: str, form: dict[str, str] | None = None, *, authorization: str | None = None
) -> tuple[int, dict]:
    headers = {"Accept": "application/json", "User-Agent": "get_userinfo.py/1.0"}
    body = None
    if form is not None:
        headers["Content-Type"] = "application/x-www-form-urlencoded"
        body = urlencode(form).encode("ascii")
    request = Request(url, data=body, headers=headers)
    if authorization is not None:
        # Keep credentials scoped to the initial request.
        request.add_unredirected_header("Authorization", authorization)

    try:
        response = urlopen(request, timeout=15)
    except HTTPError as error:
        response = error
    with response:
        status = response.code
        try:
            data = json.load(response)
        except ValueError:
            data = None
    if not isinstance(data, dict):
        if status == 200:
            raise UniQueError("UniQue の応答を JSON オブジェクトとして読み取れませんでした。")
        data = {}
    return status, data


def device_access_token(client_id: str, client_secret: str) -> str:
    status, device = request_json(
        f"{ISSUER_URL}/device_authorization",
        {"client_id": client_id, "scope": "openid profile email"},
    )
    if status != 200:
        raise UniQueError(f"デバイスコードを発行できませんでした（HTTP {status}）。")

    device_code = device.get("device_code")
    user_code = device.get("user_code")
    verification_uri = device.get("verification_uri")
    expires_in = device.get("expires_in")
    interval = device.get("interval", 5)
    if not (
        isinstance(device_code, str) and device_code
        and isinstance(user_code, str) and user_code
        and isinstance(verification_uri, str) and verification_uri.startswith("https://")
        and isinstance(expires_in, int) and expires_in > 0
        and isinstance(interval, int) and interval > 0
    ):
        raise UniQueError("UniQue のデバイス認証の応答を読み取れませんでした。")

    deadline = time.monotonic() + expires_in
    print(f"ブラウザで {verification_uri} を開いてください。", file=sys.stderr)
    print(f"コード {user_code} を入力して認証してください。", file=sys.stderr, flush=True)

    credentials = f"{quote_plus(client_id)}:{quote_plus(client_secret)}"
    basic_auth = "Basic " + base64.b64encode(credentials.encode("ascii")).decode("ascii")
    token_form = {
        "grant_type": DEVICE_GRANT_TYPE,
        "client_id": client_id,
        "device_code": device_code,
    }
    while time.monotonic() + interval < deadline:
        time.sleep(interval)
        try:
            status, data = request_json(f"{ISSUER_URL}/token", token_form, authorization=basic_auth)
        except (TimeoutError, URLError) as error:
            if isinstance(error, URLError) and not isinstance(error.reason, TimeoutError):
                raise
            interval *= 2
            continue
        if status == 200:
            token = data.get("access_token")
            if isinstance(token, str) and token:
                return token
            raise UniQueError("UniQue の応答にアクセストークンがありません。")

        error_code = data.get("error")
        if error_code == "authorization_pending":
            continue
        if error_code == "slow_down":
            interval += 5
            continue
        if error_code == "access_denied":
            raise UniQueError("デバイス認証が拒否されました。")
        if error_code == "expired_token":
            break
        raise UniQueError(f"アクセストークンを取得できませんでした（HTTP {status}）。")
    raise UniQueError("認証コードの有効時間内に承認を確認できませんでした。")


def get_access_token() -> str:
    access_token = os.environ.get(TOKEN_ENV, "").strip()
    if access_token:
        return access_token
    credentials = client_credentials()
    if credentials is not None:
        return device_access_token(*credentials)
    if sys.stdin.isatty():
        access_token = getpass("アクセストークンを入力してください。 ").strip()
        if access_token:
            return access_token
    raise UniQueError(f"{CLIENT_ID_ENV} と {CLIENT_SECRET_ENV}、または {TOKEN_ENV} を設定してください。")


def main() -> int:
    try:
        token = get_access_token()
        if not re.fullmatch(r"[A-Za-z0-9._~+/-]+=*", token):
            raise UniQueError("アクセストークンの形式を確認してください。")
        status, userinfo = request_json(USERINFO_URL, authorization=f"Bearer {token}")
    except (EOFError, KeyboardInterrupt):
        print("\n処理を中断しました。", file=sys.stderr)
        return 1
    except UniQueError as error:
        print(error, file=sys.stderr)
        return 1
    except (OSError, HTTPException):
        print("UniQue との通信または設定の読み込みに失敗しました。", file=sys.stderr)
        return 1

    if status != 200:
        print(f"ユーザー情報を取得できませんでした（HTTP {status}）。", file=sys.stderr)
        if status in (400, 401, 403):
            print("アクセストークンの有効期限と権限を確認してください。", file=sys.stderr)
        return 1

    print(json.dumps(userinfo, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
