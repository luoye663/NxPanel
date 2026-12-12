#include <ngx_config.h>
#include <ngx_core.h>
#include <ngx_http.h>

/* 两个版本使用同一符号，通过实际 HTTP 响应确认重启后生效的代码。 */
static ngx_int_t fixture_handler(ngx_http_request_t *r)
{
    ngx_http_complex_value_t body;
    ngx_str_t type = ngx_string("text/plain");

    ngx_memzero(&body, sizeof(body));
#ifdef NXPANEL_FIXTURE_LEGACY
    ngx_str_set(&body.value, "v0.0.0");
#else
    ngx_str_set(&body.value, "v1.0.0");
#endif
    return ngx_http_send_response(r, NGX_HTTP_OK, &type, &body);
}

static char *fixture_location(ngx_conf_t *cf, ngx_command_t *cmd, void *conf)
{
    ngx_http_core_loc_conf_t *location;
    location = ngx_http_conf_get_module_loc_conf(cf, ngx_http_core_module);
    location->handler = fixture_handler;
    return NGX_CONF_OK;
}

static ngx_command_t fixture_commands[] = {
    { ngx_string("nxpanel_fixture_version"), NGX_HTTP_LOC_CONF|NGX_CONF_NOARGS,
      fixture_location, 0, 0, NULL },
#ifdef NXPANEL_FIXTURE_LEGACY
    { ngx_string("nxpanel_fixture_legacy"), NGX_HTTP_LOC_CONF|NGX_CONF_NOARGS,
      fixture_location, 0, 0, NULL },
#endif
    ngx_null_command
};

static ngx_http_module_t fixture_context;

ngx_module_t ngx_http_nxpanel_fixture_module = {
    NGX_MODULE_V1,
    &fixture_context,
    fixture_commands,
    NGX_HTTP_MODULE,
    NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    NGX_MODULE_V1_PADDING
};
