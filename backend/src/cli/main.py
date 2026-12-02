"""
`orch`: the command line for running experiments.

    orch validate examples/hello/experiment.yaml
    orch run examples/hello/experiment.yaml
    orch status <experiment-id>
    orch logs <trial-id>
    orch compare <experiment-a> <experiment-b>

Talks to the API at ORCH_API_URL with ORCH_API_KEY. Run it with
`PYTHONPATH=. python -m src.cli` from backend/.
"""
import os
import sys

import typer

from src.config.loader import ConfigError, load_experiment, load_tasks

app = typer.Typer(no_args_is_help=True, add_completion=False)
admin = typer.Typer(no_args_is_help=True, help="Operator commands that talk to the database directly.")
app.add_typer(admin, name="admin")

API_URL = os.getenv("ORCH_API_URL", "http://localhost:8010")


def _load(path: str):
    try:
        spec = load_experiment(path)
        tasks = load_tasks(spec, os.path.dirname(os.path.abspath(path)))
    except ConfigError as e:
        typer.echo(str(e), err=True)
        raise typer.Exit(2)
    return spec, tasks


@app.command()
def validate(path: str):
    """Check an experiment file and its tasks without submitting anything."""
    spec, tasks = _load(path)
    variants = sum(len(agent.models) for agent in spec.agents)
    total = len(tasks) * variants * spec.seeds
    typer.echo(f"{spec.name}: {len(tasks)} tasks x {variants} agent/model variants "
               f"x {spec.seeds} seeds = {total} trials")
    if spec.budget.per_trial_usd:
        typer.echo(f"worst-case cost: ${total * spec.budget.per_trial_usd:,.2f}")


@app.command()
def run(path: str, follow: bool = typer.Option(False, "--follow", "-f")):
    """Validate locally, then POST /experiments with the spec and its tasks.
    With --follow, print status counts until the experiment finishes."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")


@app.command()
def status(experiment_id: str):
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 2")


@app.command()
def logs(trial_id: str):
    """Stream /trials/{id}/events until the trial ends."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 5")


@app.command()
def compare(experiment_a: str, experiment_b: str):
    """Per-task pass rates side by side, matched on fingerprint where possible."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 6")


@admin.command("bootstrap")
def bootstrap(tenant_slug: str, email: str):
    """Create a tenant, its owner and a first API key; print the key once."""
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 1")


def main():
    try:
        app()
    except NotImplementedError as e:
        typer.echo(f"not built yet: {e}", err=True)
        sys.exit(3)


if __name__ == "__main__":
    main()
