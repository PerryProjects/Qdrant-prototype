// The signed-in user's boards (without their content), loaded once and kept in step with what the user changes, so
// that every star and "add to board" menu knows what is where.
import { computed, reactive, watch } from 'vue'
import { addToBoard, createBoard, listBoards, removeFromBoard, type BoardSummary, type ItemKind } from './api'
import { session } from './session'

export const boards = reactive({ list: [] as BoardSummary[], loaded: false })
let loading: Promise<void> | null = null

export function loadBoards(force = false): Promise<void> {
  if (boards.loaded && !force) return Promise.resolve()
  loading ??= listBoards()
    .then((r) => {
      boards.list = r.boards
      boards.loaded = true
    })
    .finally(() => (loading = null))
  return loading
}

// Another user signs in: forget the boards of the last one.
watch(
  () => session.user?.id,
  () => {
    boards.list = []
    boards.loaded = false
  },
)

export const favorites = computed(() => boards.list.find((b) => b.favorites))

export const isOn = (b: BoardSummary | undefined, kind: ItemKind, id: string) =>
  !!b?.items.some((it) => it.kind === kind && it.id === id)

// Puts the item on the board or takes it off (shown at once, undone if the server refuses). Returns whether it is on
// the board afterwards.
export async function toggle(boardId: string, kind: ItemKind, id: string): Promise<boolean> {
  const b = boards.list.find((x) => x.id === boardId)
  if (!b) throw new Error('Board nicht gefunden.')
  const before = b.items
  const on = isOn(b, kind, id)
  b.items = on ? before.filter((it) => !(it.kind === kind && it.id === id)) : [{ kind, id }, ...before]
  try {
    await (on ? removeFromBoard : addToBoard)(boardId, kind, id)
    return !on
  } catch (e) {
    b.items = before
    throw e
  }
}

export async function toggleFavorite(kind: ItemKind, id: string): Promise<boolean> {
  await loadBoards()
  return toggle(favorites.value!.id, kind, id)
}

export async function newBoard(name: string): Promise<BoardSummary> {
  const b = await createBoard(name)
  boards.list.push(b)
  return b
}
