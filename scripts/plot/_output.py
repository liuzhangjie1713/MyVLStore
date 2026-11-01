"""Historical plots write to ignored artifacts, independently of the cwd."""
from pathlib import Path

OUTPUT_DIR = Path(__file__).resolve().parents[2] / "artifacts" / "plots"
