import SwiftUI

struct QuestionForm: View {
    let model: ChatModel
    let request: Questions
    @State private var choices: [String: [String]] = [:]
    @State private var other: [String: String] = [:]

    private var answers: [ChatAnswer] {
        request.questions.compactMap { item in
            let text = (other[item.id] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            if !text.isEmpty { return ChatAnswer(id: item.id, text: text) }
            guard let picked = choices[item.id], !picked.isEmpty else { return nil }
            return ChatAnswer(id: item.id, selected: picked)
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            ForEach(request.questions) { item in
                VStack(alignment: .leading, spacing: 10) {
                    Text(verbatim: item.question).font(.headline)
                    if item.multiSelect == true { Text("Choose any that apply").font(.footnote) }
                    ForEach(item.options ?? [], id: \.label) { option in
                        choice(option, in: item)
                    }
                    TextField("Write an answer", text: Binding(
                        get: { other[item.id] ?? "" },
                        set: { other[item.id] = $0; choices[item.id] = [] }
                    ), axis: .vertical)
                    .textFieldStyle(.roundedBorder)
                }
            }
            Button("Send answers") { Task { await model.answer(request, choices: answers) } }
                .disabled(answers.count != request.questions.count)
                .buttonStyle(.borderedProminent)
            Button("Skip questions") { Task { await model.answer(request) } }
        }
        .padding(16).background(.panel, in: RoundedRectangle(cornerRadius: 16))
        .disabled(model.busy)
    }

    private func choice(_ option: ChatQuestion.Option, in question: ChatQuestion) -> some View {
        let selected = choices[question.id, default: []].contains(option.label)
        return Button {
            other[question.id] = ""
            if selected {
                choices[question.id]?.removeAll { $0 == option.label }
            } else if question.multiSelect == true {
                choices[question.id, default: []].append(option.label)
            } else {
                choices[question.id] = [option.label]
            }
        } label: {
            HStack {
                Image(systemName: selected ? "checkmark.circle.fill" : "circle")
                VStack(alignment: .leading) {
                    Text(verbatim: option.label)
                    if let detail = option.description { Text(verbatim: detail).font(.footnote) }
                }
            }
            .multilineTextAlignment(.leading)
            .frame(minHeight: 44)
        }
        .accessibilityAddTraits(selected ? [.isSelected] : [])
    }
}
