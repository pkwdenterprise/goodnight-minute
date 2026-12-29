package pilot

// Everything a participant can be shown at night lives in this file, so it can
// be reviewed in one sitting. Nothing is generated.

type Cue struct {
	At   int // seconds from the start
	Text string
}

type Clip struct {
	ID    string // also the audio file name: audio/<ID>.mp3
	Theme string
	Title string
	Cues  []Cue
}

type Theme struct{ ID, Name string }

var Themes = []Theme{
	{"breathing", "Easy breathing"},
	{"tension", "Release tension"},
	{"good-moment", "One good moment"},
	{"tomorrow", "Leave it for tomorrow"},
}

func ThemeName(id string) string {
	for _, t := range Themes {
		if t.ID == id {
			return t.Name
		}
	}
	return id
}

func ClipByID(id string) (Clip, bool) {
	if id == LongScan.ID {
		return LongScan, true
	}
	for _, c := range Clips {
		if c.ID == id {
			return c, true
		}
	}
	return Clip{}, false
}

var Clips = []Clip{
	// One breath for each part of the body: four seconds in, six out.
	{"body-breath", "breathing", "Feet to face", []Cue{
		{0, "Breathe in. Bring your mind to your feet."},
		{4, "Breathe out. Let them go soft and heavy."},
		{10, "In, up to your legs. Notice any tightness."},
		{14, "Out, and let it go."},
		{20, "In, to your belly. Feel it rise."},
		{24, "Out, and feel it settle."},
		{30, "In, to your shoulders. Are they holding on?"},
		{34, "Out, and let them drop."},
		{40, "In, to your face. Notice your jaw."},
		{44, "Out, and let it all soften."},
		{50, "Now feel your whole body, heavy and still."},
		{55, "Rest there. Set the phone down. Goodnight."},
	}},
	{"breathing-a", "breathing", "Its own pace", []Cue{
		{0, "You can close your eyes, or rest them on something still."},
		{8, "Notice one comfortable breath. Let it find its own pace."},
		{20, "There's nothing to fix. Just the air arriving, and leaving."},
		{33, "If your mind wanders, that's fine. Come back to the next breath."},
		{46, "One more, as slow as it likes."},
		{54, "That's all. Set the phone down. Goodnight."},
	}},
	{"breathing-b", "breathing", "A longer way out", []Cue{
		{0, "Settle wherever you are. Let the bed or the chair hold you."},
		{8, "Breathe in, however feels easy."},
		{15, "And let the breath out take a little longer, if that's comfortable."},
		{27, "Again. In, gently."},
		{35, "And out, like you're fogging a window."},
		{46, "Let the next few go by on their own."},
		{54, "The rest of the night is yours. Goodnight."},
	}},
	{"tension-a", "tension", "Shoulders first", []Cue{
		{0, "Start with your hands. Let them stop holding anything."},
		{9, "If it feels good, let your shoulders soften."},
		{20, "Unclench your jaw. Let your tongue rest."},
		{31, "Smooth the space between your eyebrows."},
		{41, "Feel how heavy your legs already are."},
		{53, "Stay like that. Put the phone down. Goodnight."},
	}},
	{"tension-b", "tension", "From the feet up", []Cue{
		{0, "Bring your attention down to your feet. They're done for today."},
		{10, "Let your calves and knees go loose, if that feels all right."},
		{21, "Let your hips and back be held by whatever is under you."},
		{32, "Let your arms get heavy, all the way to the fingertips."},
		{43, "Last, your face. Let it have no expression at all."},
		{54, "Good. Nothing left to carry. Goodnight."},
	}},
	{"good-moment-a", "good-moment", "A small part of today", []Cue{
		{0, "Let today slow down behind you."},
		{7, "Recall a small part of today you enjoyed."},
		{17, "It can be tiny. A warm cup. A good song. A door held open."},
		{28, "Picture where you were. What could you see?"},
		{39, "What could you hear, or feel on your skin?"},
		{50, "Keep that one. The rest can go."},
		{55, "Phone down. Goodnight."},
	}},
	{"good-moment-b", "good-moment", "Someone in it", []Cue{
		{0, "Think of one person or animal who made today a little lighter."},
		{10, "It might have been a look, a message, or a wag of a tail."},
		{21, "Replay that moment once, slowly."},
		{34, "If today was hard, borrow a moment from another day."},
		{45, "Let it be the last thing you look at tonight."},
		{54, "Set the phone down now. Goodnight."},
	}},
	{"tomorrow-a", "tomorrow", "It can wait", []Cue{
		{0, "Your mind may still be making a list. Let it finish its sentence."},
		{9, "Name one thing that can wait until morning."},
		{20, "Picture setting it on a shelf by the door."},
		{31, "It will still be there. You don't have to hold it to keep it."},
		{43, "If another one turns up, there's room on the shelf."},
		{54, "Nothing else is due tonight. Goodnight."},
	}},
	{"tomorrow-b", "tomorrow", "Closing up", []Cue{
		{0, "Imagine walking through a quiet shop at closing time."},
		{9, "Turn off the light over whatever is unfinished."},
		{20, "Turn off the light over whatever was said."},
		{31, "Turn off the light over tomorrow. It opens later, without you."},
		{43, "One lamp left. That one is yours to switch off."},
		{54, "Set the phone down. Goodnight."},
	}},
}

// LongScan is the three-minute choice on the home page. It stays out of the
// nightly rotation, where the promise is one minute.
var LongScan = Clip{"body-breath-long", "breathing", "Feet to face, slowly", []Cue{
	{0, "Let your eyes close, or rest them on something still."},
	{10, "There's nowhere to be. Let whatever is under you hold you."},
	{20, "Breathe in, slowly."},
	{24, "And breathe out, a little longer."},
	{30, "In again."},
	{34, "And out."},
	{40, "Breathe in. Bring your mind to your feet."},
	{44, "Breathe out, and let them go heavy."},
	{50, "In, to your calves and your knees."},
	{54, "Out, and let them loosen."},
	{60, "In, to your hips. Feel their weight."},
	{64, "Out, and let them sink."},
	{80, "In, to your belly. Feel it rise."},
	{84, "Out, and feel it settle."},
	{90, "In, to your chest. Make a little room."},
	{94, "Out, and let it empty."},
	{100, "In, to your hands. Are they holding on?"},
	{104, "Out, and let your fingers open."},
	{110, "In, to your shoulders. Let them lift."},
	{114, "Out, and let them drop."},
	{130, "In, to your jaw. Notice any tightness."},
	{134, "Out, and let your teeth part."},
	{140, "In, to your eyes and your forehead."},
	{144, "Out, and let them smooth over."},
	{150, "Now feel your whole body, from your feet to your face."},
	{160, "Nothing to fix. Nothing to hold."},
	{168, "Rest there, as long as you like."},
	{174, "Set the phone down. Goodnight."},
}}

type RitualIdea struct{ ID, Text string }

// Text completes: "Tonight I'll put my phone on the charger and ..."
var RitualIdeas = []RitualIdea{
	{"read", "read two pages"},
	{"tidy", "tidy one surface"},
	{"journal", "write a line in a notebook"},
	{"talk", "talk with my family"},
}

var journalPrompts = []string{
	"What was the best ten minutes of today?",
	"What can you let go of before morning?",
	"Who would you like to thank, and for what?",
	"What did you notice today that you'd normally miss?",
	"What would make tomorrow a little easier?",
	"What felt like enough today?",
	"What are you looking forward to, however small?",
}

// JournalPrompt gives one prompt per night. The answer stays on paper.
func JournalPrompt(night string) string {
	n := len(journalPrompts)
	return journalPrompts[((DaysBetween("2027-01-01", night)%n)+n)%n]
}
