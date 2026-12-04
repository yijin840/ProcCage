# Build the ProcCage inline-hook PoC.
#
# MinHook is compiled straight from source; it has no external dependencies.
# Usage (from repo root, with MinGW-w64 on PATH):
#   make -C tools/poc/winhook

CC      ?= gcc
CFLAGS  := -O2 -Wall -Wextra -Wno-unused-parameter -shared -static-libgcc
HOOKDIR := hook
MINHOOK := minhook
BIN     := bin

HOOK_SRCS := $(HOOKDIR)/proccage_hook.c \
             $(MINHOOK)/src/buffer.c \
             $(MINHOOK)/src/hook.c \
             $(MINHOOK)/src/trampoline.c \
             $(MINHOOK)/src/hde/hde64.c

INCLUDES := -I$(MINHOOK)/include -I$(MINHOOK)/src -I$(MINHOOK)/src/hde

all: $(BIN)/proccage_hook.dll

$(BIN)/proccage_hook.dll: $(HOOK_SRCS)
	@mkdir -p $(BIN)
	$(CC) $(CFLAGS) $(INCLUDES) -o $@ $(HOOK_SRCS) -lws2_32

clean:
	rm -f $(BIN)/proccage_hook.dll

.PHONY: all clean
