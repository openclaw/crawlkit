package cache

// Darwin defines O_SEARCH as O_EXEC | O_DIRECTORY in <sys/fcntl.h>.
// x/sys/unix exposes O_DIRECTORY. Its missing O_EXEC value is below.
const directorySearchFlag = 0x40000000
