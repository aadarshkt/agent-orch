"""
Orchestrator — compiles WorkflowConfig into a LangGraph StateGraph.

The make_node_func is a thin dispatcher that resolves:
  agent → node type → executor
and delegates execution entirely to the executor.
"""
import asyncio
import dataclasses
import time
import traceback
from datetime import datetime, timezone
from typing import Callable, Any, Dict, Optional
from langgraph.graph import StateGraph, START, END
from src.config.schema import WorkflowConfig
from src.engine.state import WorkflowState
from src.registry.executor_registry import get_executor
from src.registry.base_executor import ExecutionContext
from src.engine.templating import render, template_context, node_outputs


def make_node_func(
    node_config: dict,
    agent_data: dict,
    node_type_data: dict,
    context: ExecutionContext,
) -> Callable:
    """
    Creates a LangGraph node function that delegates to the appropriate executor.

    Args:
        node_config: {id, agent_id, requires_approval} from the workflow definition
        agent_data: {name, node_type_key, params} resolved from DB
        node_type_data: {executor_key, config_schema, ...} resolved from DB
        context: Runtime dependencies (event bus, thread_id, etc.)
    """

    node_id = node_config["id"]
    executor_key = node_type_data["executor_key"]
    node_context = dataclasses.replace(context, node_id=node_id) if context else None

    def emit(event: str, data: str, level: str = "info") -> None:
        bus = getattr(context, "event_bus", None)
        if bus:
            bus.publish_sync(
                context.thread_id,
                {"event": event, "node": node_id, "level": level, "data": data},
            )

    def node_func(state: WorkflowState) -> WorkflowState:
        started = time.time()
        emit("node_started", f"Started {node_id} ({agent_data['name']}, {executor_key})")
        try:
            executor = get_executor(executor_key)

            # Build the config dict the executor receives. Params are rendered
            # against the run inputs here, so every executor sees concrete
            # values and none of them needs to know about templating.
            exec_config = {
                "id": node_id,
                "type": agent_data["node_type_key"],
                "agent_name": agent_data["name"],
                "params": render(
                    agent_data["params"] or {},
                    template_context(dict(state), getattr(context, "thread_id", "")),
                ),
            }

            print(f"Executing node: {node_id} "
                  f"(agent: {exec_config['agent_name']}, "
                  f"executor: {executor_key})")

            # Run the async executor from sync LangGraph context
            loop = asyncio.new_event_loop()
            try:
                result = loop.run_until_complete(
                    executor.execute(exec_config, dict(state), node_context)
                )
            finally:
                loop.close()

            # Record that this node finished, whatever the executor chose to
            # write. This is the only place every node passes through, so it is
            # the only reliable place to answer "which steps have run".
            completed = list(result.get("completed_steps") or [])
            if node_id not in completed:
                completed.append(node_id)
            result["completed_steps"] = completed

            failed = result.get("status") in FAILED_STATUSES or bool(result.get("error"))
            result = _record_outcome(
                result, node_id, started,
                status="failed" if failed else "completed",
                error=result.get("error") if failed else None,
            )
            if failed:
                emit("node_failed", f"{node_id} failed: {result.get('error') or 'no error message'}", "error")
            else:
                emit("node_finished", f"{node_id} finished in {_fmt_duration(started)}")
            return result

        except Exception as e:
            print(f"Error executing node {node_id}: {str(e)}")
            emit("node_failed", f"{node_id} failed: {e}", "error")
            # Preserve upstream state (messages/artifacts) on failure.
            return _record_outcome(
                {
                    **state,
                    "error": str(e),
                    "status": "failed",
                    "current_step": node_id,
                },
                node_id, started,
                status="failed", error=str(e), tb=traceback.format_exc(),
            )

    return node_func


FAILED_STATUSES = ("failed", "error", "failure")


def _fmt_duration(started: float) -> str:
    return f"{time.time() - started:.1f}s"


def _record_outcome(
    result: Dict[str, Any],
    node_id: str,
    started: float,
    status: str,
    error: Optional[str] = None,
    tb: Optional[str] = None,
) -> Dict[str, Any]:
    """Stamp a node's timing and outcome into its own artifact keys.

    `status` and `error` on the state are single slots that the next node
    overwrites, so the per-node record is what survives to the end of the run.
    `failed_steps` accumulates so a failure branch that recovers cleanly still
    leaves the run marked as failed.
    """
    finished = time.time()
    artifacts = dict(result.get("artifacts") or {})
    artifacts[f"{node_id}_started_at"] = _iso(started)
    artifacts[f"{node_id}_finished_at"] = _iso(finished)
    artifacts[f"{node_id}_duration_ms"] = int((finished - started) * 1000)
    artifacts[f"{node_id}_status"] = status
    if error:
        artifacts[f"{node_id}_error"] = error
    if tb:
        artifacts[f"{node_id}_traceback"] = tb
    failed_steps = list(result.get("failed_steps") or [])
    if status == "failed" and node_id not in failed_steps:
        failed_steps.append(node_id)
    return {**result, "artifacts": artifacts, "failed_steps": failed_steps}


def _iso(ts: float) -> str:
    return datetime.fromtimestamp(ts, tz=timezone.utc).isoformat()


def evaluate_condition(condition: str, state: WorkflowState) -> bool:
    """
    Evaluates an edge condition against the current workflow state.
    Supports:
      - Empty / None: Always True
      - 'success' / 'completed' / 'ok': Step completed without error
      - 'failure' / 'failed' / 'error': Step failed or has an error
      - 'approved': Step was approved
      - 'rejected': Step was rejected
      - Boolean / Python expressions: Evaluated with state variables in scope.
        ``outputs`` maps node id -> the structured outputs that node wrote,
        e.g. ``outputs['triage'].get('actionable') == True``.
    """
    if not condition or not condition.strip():
        return True

    cond = condition.strip()
    cond_lower = cond.lower()

    if cond_lower in ("success", "completed", "ok"):
        return state.get("status") in ("completed", "success", "ok") and not state.get("error")
    if cond_lower in ("failure", "failed", "error"):
        return state.get("status") in ("failed", "error", "failure") or bool(state.get("error"))
    if cond_lower == "approved":
        return state.get("approval_status") == "approved"
    if cond_lower == "rejected":
        return state.get("approval_status") == "rejected"

    # Expression evaluation in safe environment
    safe_globals = {"__builtins__": {}}
    safe_locals = {
        "status": state.get("status"),
        "error": state.get("error"),
        "approval_status": state.get("approval_status"),
        "current_step": state.get("current_step"),
        "artifacts": state.get("artifacts") or {},
        "outputs": node_outputs(state.get("artifacts") or {}),
        "inputs": state.get("inputs") or {},
        "messages": state.get("messages") or [],
        "state": state,
        "True": True,
        "False": False,
        "None": None,
        "len": len,
        "str": str,
        "int": int,
        "float": float,
        "bool": bool,
    }
    try:
        res = eval(cond, safe_globals, safe_locals)
        return bool(res)
    except Exception as e:
        print(f"Condition evaluation warning for '{cond}': {e}")
        return False


def compile_workflow(
    config: WorkflowConfig,
    agents_map: Dict[str, dict],
    node_types_map: Dict[str, dict],
    context: ExecutionContext,
    checkpointer: Any = None,
):
    """
    Compiles a WorkflowConfig into a LangGraph StateGraph.

    Args:
        config: Parsed workflow configuration
        agents_map: agent_id → agent data dict from DB
        node_types_map: type_key → node type data dict from DB
        context: ExecutionContext with event_bus, thread_id, etc.
        checkpointer: LangGraph checkpointer for state persistence
    """
    graph = StateGraph(WorkflowState)
    interrupt_before = []

    # 1. Node injection
    for node in config.nodes:
        agent_data = agents_map.get(node.agent_id)
        if not agent_data:
            raise ValueError(f"Agent '{node.agent_id}' not found in registry.")

        node_type_data = node_types_map.get(agent_data["node_type_key"])
        if not node_type_data:
            raise ValueError(
                f"Node type '{agent_data['node_type_key']}' not found for "
                f"agent '{node.agent_id}'."
            )

        graph.add_node(
            node.id,
            make_node_func(node.model_dump(), agent_data, node_type_data, context),
        )

        # 2. HITL injection
        if config.hitl_enabled and node.requires_approval:
            interrupt_before.append(node.id)

    # 3. Edge injection: group edges by source node to support conditional branching and fallback
    edges_by_source: Dict[str, list] = {}
    for edge in config.edges:
        edges_by_source.setdefault(edge.from_node, []).append(edge)

    for from_node, edge_list in edges_by_source.items():
        has_condition = any(bool(e.condition and e.condition.strip()) for e in edge_list)
        if not has_condition and len(edge_list) == 1:
            graph.add_edge(from_node, edge_list[0].to_node)
        else:
            def make_router(out_edges):
                def route(state: WorkflowState):
                    for e in out_edges:
                        if not e.condition or evaluate_condition(e.condition, state):
                            return e.to_node
                    return END
                return route

            path_map = {e.to_node: e.to_node for e in edge_list}
            path_map[END] = END
            graph.add_conditional_edges(
                from_node,
                make_router(edge_list),
                path_map,
            )

    # Connect start and end nodes
    incoming_edges = {edge.to_node for edge in config.edges}
    start_nodes = [node.id for node in config.nodes if node.id not in incoming_edges]
    for node_id in start_nodes:
        graph.add_edge(START, node_id)

    outgoing_edges = {edge.from_node for edge in config.edges}
    end_nodes = [node.id for node in config.nodes if node.id not in outgoing_edges]
    for node_id in end_nodes:
        graph.add_edge(node_id, END)

    compiled_graph = graph.compile(
        checkpointer=checkpointer,
        interrupt_before=interrupt_before if interrupt_before else None,
    )

    return compiled_graph
