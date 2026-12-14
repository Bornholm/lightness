/* WASI has no popen: the shell of SQLite gets one that fails. */
#include <errno.h>
#include <stdio.h>
static inline FILE *popen(const char *cmd, const char *mode) {
  (void)cmd;
  (void)mode;
  errno = ENOSYS;
  return NULL;
}
static inline int pclose(FILE *f) {
  (void)f;
  return -1;
}
