#include <string.h>

#include "record.h"

/* Sets the file's display name; names that don't fit are refused. */
int set_name(struct toy_ctx *ctx, const char *name)
{
    if (strlen(name) >= sizeof(ctx->name))
        return -1;
    strcpy(ctx->name, name);
    return 0;
}
