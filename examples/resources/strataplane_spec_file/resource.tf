resource "strataplane_spec_file" "telegraf_system" {
  path    = "layers/telegraf-system.toml"
  content = file("${path.module}/specs/layers/telegraf-system.toml")
}
