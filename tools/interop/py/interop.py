import argparse
import asyncio
import logging
import os
import re
import sys
import threading
import uuid
from importlib.metadata import version
from pathlib import Path

GROUP = "DEFAULT_GROUP"
NAMESPACE = "sdk-test"


def require(condition, step):
    if not condition:
        raise RuntimeError(step)
    print("OK", step, flush=True)


def http(addr, user, password, key):
    from nacos import NacosClient

    client = NacosClient(addr, namespace=NAMESPACE, username=user, password=password,
                         logDir=str(Path.cwd()), log_level=logging.CRITICAL)
    require(client.token, "login")
    changed = threading.Event()

    def listener(event):
        if (event["namespace"], event["group"], event["data_id"], event["content"]) == (
                NAMESPACE, GROUP, key, "second"):
            changed.set()

    require(client.publish_config(key, GROUP, "first"), "publish")
    try:
        # Keep the initial snapshot so the SDK sends its MD5 in the first long poll.
        require(client.get_config(key, GROUP) == "first", "read")
        client.add_config_watcher(key, GROUP, listener, content="first")
        try:
            print("OK subscribe", flush=True)
            require(client.publish_config(key, GROUP, "second"), "update")
            require(changed.wait(45), "callback")
            require(client.get_config(key, GROUP, no_snapshot=True) == "second", "reread")
        finally:
            client.remove_config_watcher(key, GROUP, listener)
    finally:
        require(client.remove_config(key, GROUP), "delete")
    require(client.get_config(key, GROUP, no_snapshot=True) is None, "absent")


async def grpc(addr, user, password, key):
    from v2.nacos import ClientConfigBuilder, ConfigParam, NacosConfigService

    config = (ClientConfigBuilder().server_address(addr).namespace_id(NAMESPACE)
              .username(user).password(password).log_level(logging.CRITICAL)
              .log_dir(str(Path.cwd())).cache_dir(str(Path.cwd() / "cache")).build())
    config.disable_use_config_cache = True
    client = await asyncio.wait_for(NacosConfigService.create_config_service(config), 20)
    initial, changed = asyncio.Event(), asyncio.Event()

    async def listener(tenant, group, data_id, content):
        if (tenant, group, data_id) == (NAMESPACE, GROUP, key):
            if content == "first":
                initial.set()
            if content == "second":
                changed.set()

    def param(content=""):
        return ConfigParam(data_id=key, group=GROUP, content=content)

    try:
        auth = client.grpc_client_proxy.nacos_server_connector.auth_client
        require(await asyncio.wait_for(auth.get_access_token(), 8), "login")
        require(await client.publish_config(param("first")), "publish")
        try:
            # Subscribe before get_config seeds the SDK cache. Wait for the initial
            # batch listen so its response cannot be mistaken for an update push.
            await client.add_listener(key, GROUP, listener)
            try:
                print("OK subscribe", flush=True)
                require(await client.get_config(param()) == "first", "read")
                require(await asyncio.wait_for(initial.wait(), 15), "initial")
                require(await client.publish_config(param("second")), "update")
                require(await asyncio.wait_for(changed.wait(), 45), "callback")
                require(await client.get_config(param()) == "second", "reread")
            finally:
                await client.remove_listener(key, GROUP, listener)
        finally:
            require(await client.remove_config(param()), "delete")
        require(await client.get_config(param()) == "", "absent")
    finally:
        await client.shutdown()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("http", "grpc"))
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    if args.mode == "http":
        from nacos import NacosClient
        require(version("nacos-sdk-python") == "1.0.0" and callable(NacosClient.add_config_watcher), "load")
    else:
        from v2.nacos import ClientConfigBuilder, ConfigParam, NacosConfigService
        require(version("nacos-sdk-python") == "2.0.11" and callable(NacosConfigService.add_listener)
                and ClientConfigBuilder().build().grpc_config.port_offset == 1000, "load")
    if args.check:
        return
    addr, user, password, ns = (os.getenv("NACOS_" + k, "") for k in ("ADDR", "USERNAME", "PASSWORD", "NAMESPACE"))
    port = re.fullmatch(r"127\.0\.0\.1:([1-9][0-9]{0,4})", addr)
    if not port or int(port[1]) > 64535 or ns != NAMESPACE or not user.strip() or not password.strip():
        raise ValueError("fixture")
    key = f"interop-py-{args.mode}-{uuid.uuid4().hex}"
    print("DATA_ID", key, flush=True)
    if args.mode == "http":
        http(addr, user, password, key)
    else:
        asyncio.run(grpc(addr, user, password, key))


if __name__ == "__main__":  # The legacy watcher uses multiprocessing on Windows.
    logging.disable(logging.CRITICAL)
    try:
        main()
    except Exception as error:
        code = getattr(error, "error_code", getattr(error, "code", None))
        print("FAIL", type(error).__name__, code if isinstance(code, int) else "", flush=True)
        sys.exit(1)
