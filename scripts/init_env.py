"""Create a private local .env with random service signing credentials."""
from __future__ import annotations

import argparse
import os
from pathlib import Path
import secrets

ROOT = Path(__file__).resolve().parent.parent


def create_env(output: Path) -> None:
    media_secret = secrets.token_hex(32)
    live_secret = secrets.token_hex(32)
    values = {
        "BFF_MEDIA_SIGN_SECRET": media_secret,
        "MEDIA_SIGN_SECRET": media_secret,
        "BFF_LIVE_TOKEN_SECRET": live_secret,
        "MEDIA_LIVE_TOKEN_SECRET": live_secret,
        "BFF_SESSION_SECRET": secrets.token_hex(32),
    }
    lines = []
    for line in (ROOT / "deploy/.env.example").read_text(encoding="utf-8").splitlines():
        key = line.partition("=")[0]
        lines.append(f"{key}={values[key]}" if key in values else line)
    # Exclusive creation avoids overwriting an existing deployment's credentials.
    fd = os.open(output, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as file:
        file.write("\n".join(lines) + "\n")


def main() -> None:
    parser = argparse.ArgumentParser(description="生成私有 .env，不覆盖已有配置，不输出密钥")
    parser.add_argument("--output", type=Path, default=ROOT / ".env")
    args = parser.parse_args()
    try:
        create_env(args.output)
    except FileExistsError:
        parser.exit(1, "配置文件已存在，未覆盖。请在本地编辑该文件。\n")
    print(f"已创建私有配置：{args.output}")
    print("首次启动管理员账号为 admin，初始口令为 123456；首次登录后必须修改。")


if __name__ == "__main__":
    main()
