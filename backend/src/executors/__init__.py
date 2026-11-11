"""
Auto-imports all executor modules to trigger @register_executor decorators.
Add new executor imports here when creating new execution strategies.
"""
from src.executors import (
    cli_agent_executor,
    git_commit_executor,
    github_pr_executor,
    alert_notify_executor,
)
