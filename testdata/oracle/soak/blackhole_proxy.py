#!/usr/bin/env python3
"""TCP proxy that imitates a firewall/NAT silently forgetting connections.
POST /freeze      existing connections stop forwarding forever (sockets stay open, no FIN/RST)
POST /freeze-all  as /freeze, and new connections are accepted but never answered
POST /heal        new connections forward again (frozen ones stay dead)
GET  /stats
"""
import asyncio, json, os

TARGET = os.environ.get("PROXY_TARGET", "oracle")
PORTS = tuple(int(p) for p in os.environ.get("PROXY_PORTS", "1521,2484").split(","))
CONTROL_PORT = int(os.environ.get("PROXY_CONTROL_PORT", "8090"))
state = {"freeze_new": False, "total": 0}
conns = set()


class Conn:
    def __init__(self, port):
        self.port, self.frozen = port, False


async def pump(c, r, w):
    try:
        while True:
            b = await r.read(65536)
            if not b:
                break
            if c.frozen:
                continue  # swallow silently
            w.write(b)
            await w.drain()
    except (ConnectionError, OSError):
        pass


async def handle(port, cr, cw):
    c = Conn(port)
    state["total"] += 1
    conns.add(c)
    up = None
    try:
        if state["freeze_new"]:
            c.frozen = True
            while await cr.read(65536):
                pass
            return
        ur, up = await asyncio.open_connection(TARGET, port)
        t1 = asyncio.create_task(pump(c, cr, up))  # client -> server
        t2 = asyncio.create_task(pump(c, ur, cw))  # server -> client
        await asyncio.wait({t1, t2}, return_when=asyncio.FIRST_COMPLETED)
        if c.frozen and not t1.done():
            await t1  # server gave up first: stay silent until the client closes
        t1.cancel(); t2.cancel()
    except (ConnectionError, OSError):
        pass
    finally:
        conns.discard(c)
        for w in (cw, up):
            if w:
                w.close()


async def control(r, w):
    line = (await r.readline()).decode()
    while (await r.readline()) not in (b"\r\n", b""):
        pass
    path = line.split(" ")[1] if " " in line else ""
    if path in ("/freeze", "/freeze-all"):
        for c in conns:
            c.frozen = True
        state["freeze_new"] = path == "/freeze-all"
    elif path == "/heal":
        state["freeze_new"] = False
    body = json.dumps({"open": len(conns), "frozen_open": sum(c.frozen for c in conns), **state}).encode()
    w.write(b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s" % (len(body), body))
    await w.drain()
    w.close()


async def main():
    for p in PORTS:
        await asyncio.start_server(lambda r, w, p=p: handle(p, r, w), "0.0.0.0", p)
    await asyncio.start_server(control, "0.0.0.0", CONTROL_PORT)
    await asyncio.Event().wait()


asyncio.run(main())
