# Import the entire tenant spec tree as an authoritative bundle:
tofu import strataplane_spec_bundle.telemetry authoritative

# Or import specific paths as a non-authoritative bundle:
tofu import strataplane_spec_bundle.telemetry layers/telegraf-system.toml,routes/victoriametrics.toml
