module github.com/SmartTarun/OpsReport.ai/enterprise

go 1.24

require github.com/SmartTarun/OpsReport.ai/core v0.0.0

// Enterprise consumes core only through its published API (core/pkg/...).
replace github.com/SmartTarun/OpsReport.ai/core => ../core
