#!/usr/bin/env python3
"""Example Eusocia BYO stdio adapter (eusocia.adapter/v1).

Speaks NDJSON MessageEnvelopes on stdin/stdout: prepare, invoke, event,
result. It safely evaluates basic numeric math expressions by walking the
AST -- dynamic code execution is never used, and only the operators
+ - * / **, unary +/-, and calls to abs/min/max/sqrt are allowed.
Standard library only.
"""

import ast
import hashlib
import json
import math
import operator
import platform
import sys

ADAPTER_VERSION = "eusocia.adapter/v1"

BIN_OPS = {
    ast.Add: operator.add,
    ast.Sub: operator.sub,
    ast.Mult: operator.mul,
    ast.Div: operator.truediv,
    ast.Pow: operator.pow,
}
UNARY_OPS = {
    ast.UAdd: operator.pos,
    ast.USub: operator.neg,
}
FUNCS = {
    "abs": abs,
    "min": min,
    "max": max,
    "sqrt": math.sqrt,
}
MAX_NODES = 200
MAX_PRECISION = 50


def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()


def config_value(value):
    """Decode one eusocia.Value ({kind, ...}) from an invoke config."""
    if not isinstance(value, dict):
        return value
    kind = value.get("kind")
    if kind == "string":
        return value.get("string", "")
    if kind == "bool":
        return bool(value.get("bool", False))
    if kind == "int":
        return int(value.get("int", 0))
    if kind == "decimal":
        return float(value.get("decimal", "0"))
    for key in ("string", "bool", "int", "decimal"):
        if key in value:
            return value[key]
    return None


def check_number(value):
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise ValueError("expression did not produce a number")
    if isinstance(value, float) and not math.isfinite(value):
        raise ValueError("result is not finite")
    return value


def evaluate_node(node):
    if isinstance(node, ast.Constant):
        value = node.value
        if isinstance(value, bool) or not isinstance(value, (int, float)):
            raise ValueError(f"unsupported constant: {value!r}")
        return check_number(value)
    if isinstance(node, ast.BinOp):
        op = BIN_OPS.get(type(node.op))
        if op is None:
            raise ValueError(f"unsupported operator: {type(node.op).__name__}")
        left = evaluate_node(node.left)
        right = evaluate_node(node.right)
        if isinstance(node.op, ast.Pow) and abs(right) > 1000:
            raise ValueError("exponent too large")
        result = op(left, right)
        if isinstance(result, complex):
            raise ValueError("result is not a real number")
        return check_number(result)
    if isinstance(node, ast.UnaryOp):
        op = UNARY_OPS.get(type(node.op))
        if op is None:
            raise ValueError(f"unsupported operator: {type(node.op).__name__}")
        return check_number(op(evaluate_node(node.operand)))
    if isinstance(node, ast.Call):
        if node.keywords:
            raise ValueError("keyword arguments are not supported")
        if not isinstance(node.func, ast.Name) or node.func.id not in FUNCS:
            raise ValueError("unsupported function call")
        name = node.func.id
        args = [evaluate_node(arg) for arg in node.args]
        if name in ("abs", "sqrt") and len(args) != 1:
            raise ValueError(f"{name} takes exactly one argument")
        if name in ("min", "max") and len(args) < 1:
            raise ValueError(f"{name} takes at least one argument")
        result = FUNCS[name](*args)
        if isinstance(result, complex):
            raise ValueError("result is not a real number")
        return check_number(result)
    raise ValueError(f"unsupported expression element: {type(node).__name__}")


def evaluate_expr(expr):
    try:
        tree = ast.parse(expr, mode="eval")
    except SyntaxError as exc:
        raise ValueError(f"invalid expression: {exc.msg}") from None
    if sum(1 for _ in ast.walk(tree)) > MAX_NODES:
        raise ValueError("expression is too large")
    return evaluate_node(tree.body)


def format_result(value, precision):
    if precision is not None:
        if precision < 0 or precision > MAX_PRECISION:
            raise ValueError(f"config 'precision' out of range (0..{MAX_PRECISION})")
        return format(float(value), f".{precision}f")
    if isinstance(value, float) and value.is_integer():
        return str(int(value))
    return str(value)


def handle_prepare(env):
    prepare = env.get("prepare") or {}
    version = prepare.get("version", "") if isinstance(prepare, dict) else ""
    if version and version != ADAPTER_VERSION:
        payload = {
            "ready": False,
            "error": f'unsupported adapter version "{version}", want "{ADAPTER_VERSION}"',
        }
    else:
        payload = {
            "ready": True,
            "runtime_version": "python " + platform.python_version(),
        }
    send({"type": "prepare", "id": env.get("id", ""), "payload": payload})


def handle_invoke(env):
    msg_id = env.get("id", "")
    invoke = env.get("invoke") or {}
    config = invoke.get("config") or {}
    send({
        "type": "event",
        "id": msg_id,
        "event": {
            "type": "progress",
            "level": "info",
            "message": "evaluating expression",
            "progress": 0.5,
        },
    })
    try:
        expr = config_value(config.get("expr"))
        if not isinstance(expr, str) or not expr.strip():
            raise ValueError("missing required config 'expr' (string)")
        if config_value(config.get("fail_check")) is True:
            send({
                "type": "result",
                "id": msg_id,
                "result": {
                    "status": "domain_failed",
                    "error": "fail_check requested: domain failure",
                },
            })
            return
        precision = config_value(config.get("precision"))
        if precision is not None and (
            isinstance(precision, bool) or not isinstance(precision, int)
        ):
            raise ValueError("config 'precision' must be an int")
        result = format_result(evaluate_expr(expr), precision)
    except Exception as exc:  # clean domain outcome, never a traceback
        message = str(exc) or exc.__class__.__name__
        send({
            "type": "result",
            "id": msg_id,
            "result": {"status": "domain_failed", "error": message},
        })
        return
    digest = hashlib.sha256(f"{expr}\n{result}".encode("utf-8")).hexdigest()
    send({
        "type": "result",
        "id": msg_id,
        "result": {
            "status": "ok",
            "outputs": {"result": {"kind": "string", "string": result}},
            "evidence_digests": {"eval": "sha256:" + digest},
        },
    })


def main():
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            env = json.loads(line)
        except json.JSONDecodeError as exc:
            send({
                "type": "result",
                "result": {
                    "status": "infra_error",
                    "error": f"malformed NDJSON message: {exc}",
                },
            })
            continue
        if not isinstance(env, dict):
            send({
                "type": "result",
                "result": {
                    "status": "infra_error",
                    "error": "malformed NDJSON message: not an object",
                },
            })
            continue
        msg_type = env.get("type", "")
        if msg_type == "prepare":
            handle_prepare(env)
        elif msg_type == "invoke":
            handle_invoke(env)
        else:
            send({
                "type": "result",
                "id": env.get("id", ""),
                "result": {
                    "status": "infra_error",
                    "error": f'unsupported message type "{msg_type}"',
                },
            })


if __name__ == "__main__":
    main()
