"""米家账号交互登录并生成旧格式导入文件 ./data/mi_creds.json (0600 权限)。

生产服务从数据库读取登录态。仅数据库尚无凭据时，media 重启会导入此文件并删除它；
已有数据库凭据时，请使用控制台登录更新账号，不要依靠覆盖 JSON 更新登录态。

用法:
  MI_USER=你的小米账号 MI_PASS=你的密码 make mi-login
  或:
  analyzer/.venv/bin/python scripts/mi_login.py --user 账号 --pass 密码 [--force]
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import sys
from urllib.parse import parse_qs, unquote, urlparse

import requests

ROOT = pathlib.Path(__file__).resolve().parent.parent
DEFAULT_CREDS_PATH = ROOT / "data" / "mi_creds.json"
UA = {"User-Agent": "Android-7.1.1-1.0.0-ONEPLUS A3010-136-QNSQ/1.0.0 MICloud/1.0"}


def save_creds(path: pathlib.Path, creds: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(str(path), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(creds, f, ensure_ascii=False, indent=2)
    try:
        os.chmod(path, 0o600)
    except OSError:
        pass
    print(f"[mi_login] 凭据已保存至 {path}（权限 0600，切勿提交到 Git）")


def service_login(s: requests.Session, cookies=None) -> dict:
    r = s.get("https://account.xiaomi.com/pass/serviceLogin?sid=xiaomiio&_json=true", cookies=cookies, timeout=10)
    return json.loads(r.text.replace("&&&START&&&", ""))


def password_auth(s: requests.Session, user: str, pwd: str) -> dict:
    d1 = service_login(s, cookies={"userId": user})
    data = {
        "sid": "xiaomiio",
        "_json": "true",
        "qs": "%3Fsid%3Dxiaomiio%26_json%3Dtrue",
        "_sign": d1["_sign"],
        "user": user,
        "hash": hashlib.md5(pwd.encode()).hexdigest().upper(),
    }
    r = s.post("https://account.xiaomi.com/pass/serviceLoginAuth2", data=data, timeout=10)
    return json.loads(r.text.replace("&&&START&&&", ""))


def chase_location(s: requests.Session, loc: str, max_hops: int = 15) -> dict:
    got: dict = {}
    url = loc
    for _ in range(max_hops):
        r = s.get(url, allow_redirects=False, timeout=10)
        for c in r.cookies:
            got[c.name] = c.value
        nxt = r.headers.get("Location")
        if nxt:
            url = nxt
            continue
        body = r.text
        if "&&&START&&&" in body:
            try:
                j = json.loads(body.replace("&&&START&&&", ""))
                got.update({k: j[k] for k in ("userId", "ssecurity") if j.get(k)})
                if j.get("location"):
                    url = j["location"]
                    continue
            except Exception:
                pass
        q = parse_qs(urlparse(str(r.url)).query)
        followed = False
        for key in ("skipUrl", "callback", "_redirectUrl"):
            if key in q:
                url = unquote(q[key][0])
                followed = True
                break
        if not followed:
            break
    return got


def two_factor(s: requests.Session, user: str, pwd: str) -> str:
    d2 = password_auth(s, user, pwd)
    nurl = d2.get("notificationUrl")
    if not nurl:
        raise RuntimeError(f"需要二次验证但未返回 notificationUrl: {d2.get('code')} / {d2.get('securityStatus')}")
    d3 = json.loads(
        s.get(
            nurl.replace("/fe/service/identity/authStart", "/identity/list")
            + ("&" if "?" in nurl else "?")
            + "_json=true",
            timeout=10,
        ).text.replace("&&&START&&&", "")
    )
    flag = d3.get("flag")
    name = {4: "Phone", 8: "Email"}.get(flag)
    if not name:
        raise RuntimeError(f"未知的二次验证方式: {d3}\n如果是安全手机确认页面，请在浏览器打开:\n{nurl}")
    d4 = json.loads(
        s.get(f"https://account.xiaomi.com/identity/auth/verify{name}?_flag={flag}&_json=true", timeout=10)
        .text.replace("&&&START&&&", "")
    )
    print("验证目标:", d4.get("maskedPhone") or d4.get("maskedEmail"))
    while True:
        input("按回车发送验证码...")
        r = s.post(
            f"https://account.xiaomi.com/identity/auth/send{name}Ticket",
            data={"_json": "true", "icode": "", "retry": "0"},
            timeout=10,
        )
        d5 = json.loads(r.text.replace("&&&START&&&", ""))
        print("send ticket:", d5.get("code"), d5.get("reason") or d5.get("desc"))
        if d5.get("code") == 0:
            break
        print("(若限流 code 20024，请等待 5 分钟再试)")
    ticket = input("输入收到的验证码: ").strip()
    r = s.post(
        f"https://account.xiaomi.com/identity/auth/verify{name}?_flag={flag}&ticket={ticket}&trust=false&_json=true",
        timeout=10,
    )
    d = json.loads(r.text.replace("&&&START&&&", ""))
    if d.get("code") != 0:
        raise RuntimeError(f"验证码校验失败: {d}")
    return d.get("location")


def main() -> None:
    ap = argparse.ArgumentParser(description="米家账号登录工具")
    ap.add_argument("--user", default=os.getenv("MI_USER", ""), help="小米账号（手机号/邮箱/小米ID）")
    ap.add_argument("--password", "--pass", dest="password", default=os.getenv("MI_PASS", ""), help="小米密码")
    ap.add_argument("--creds", default=os.getenv("MEDIA_MI_CREDS_PATH", str(DEFAULT_CREDS_PATH)), help="旧格式导入文件路径；数据库已有凭据时请在控制台重新登录")
    ap.add_argument("--force", action="store_true", help="忽略缓存的 passToken 强制重登")
    args = ap.parse_args()

    user = args.user or input("请输入小米账号 (手机号/邮箱/ID): ").strip()
    pwd = args.password or input("请输入小米密码: ").strip()
    if not user or not pwd:
        sys.exit("账号和密码不能为空")

    creds_path = pathlib.Path(args.creds)
    cached = json.loads(creds_path.read_text(encoding="utf-8")) if creds_path.exists() else {}

    s = requests.Session()
    s.headers.update(UA)

    if cached.get("passToken") and not args.force:
        d = service_login(s, cookies={"userId": user, "passToken": cached["passToken"]})
        if d.get("code") == 0 and d.get("ssecurity"):
            svc = s.cookies.get("serviceToken") or ""
            if not svc and d.get("location"):
                chase_location(s, d["location"])
                svc = s.cookies.get("serviceToken") or ""
            save_creds(
                creds_path,
                {
                    "userId": str(d.get("userId", user)),
                    "serviceToken": svc or cached.get("serviceToken", ""),
                    "ssecurity": d["ssecurity"],
                    "passToken": d.get("passToken") or cached["passToken"],
                },
            )
            print("[mi_login] passToken 静默续期成功！")
            return
        print("[mi_login] passToken 已失效，改用密码登录...")

    d2 = password_auth(s, user, pwd)
    loc = d2.get("location")
    if not loc and d2.get("securityStatus") == 16:
        print("[mi_login] 触发小米账号二次验证...")
        loc = two_factor(s, user, pwd)
        d2 = password_auth(s, user, pwd)
        loc = d2.get("location") or loc
    if not loc:
        sys.exit(f"登录未完成 (securityStatus={d2.get('securityStatus')})，若有提示链接请在浏览器确认后重试: {d2.get('notificationUrl')}")

    got = chase_location(s, loc)
    svt = s.cookies.get("serviceToken") or got.get("serviceToken")
    uid = str(got.get("userId") or s.cookies.get("userId") or "")
    if not svt or not uid:
        sys.exit("未能获取 serviceToken / userId")

    save_creds(
        creds_path,
        {
            "userId": uid,
            "serviceToken": svt,
            "ssecurity": got.get("ssecurity", ""),
            "passToken": got.get("passToken", ""),
        },
    )
    print(f"[mi_login] 登录成功！userId={uid}")


if __name__ == "__main__":
    main()
